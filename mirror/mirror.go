// Package mirror is the **refresh metadata** verb: everything Autotaggerr does
// that reads MusicBrainz and writes nothing to disk.
//
// It is one implementation driven by a Scope, so "refresh this artist" and
// "refresh the whole collection on a schedule" are the same code with a different
// set of MBIDs in it. Before this they were separate functions, and they had
// silently drifted apart — the per-artist path never fetched edition lists at all,
// so an artist page stayed cold right after the user pressed Refresh on it.
//
// # It never writes files
//
// This package fetches, stores in the cache, re-links releases that moved
// release-group, and reports what changed. It does not re-tag files and does not
// tell Plex anything. That is a deliberate split: a button labelled *Refresh
// metadata* that also rewrote four hundred files would be lying about its scope,
// and tag writes touch the user's actual audio files.
//
// What acts on the result is the scan (which owns file writes) and the tag verb.
// A run reports the releases whose content changed upstream; `process.Runner` re-tags
// those in its own pass, and a user who wants it now presses Tag files.
//
// # Why it is scheduled
//
// MusicBrainz is rate limited to roughly one request per second, and that budget
// is spent by whoever asks first. On demand, the person who discovers every
// expired entry is the user, waiting on a page. On a schedule, the cost lands in a
// job nobody is watching.
//
// Two properties make a multi-hour collection pass tolerable. It is **resumable**:
// a pass fetches only what is missing or expired, so an interrupted run costs
// nothing on the next one and no cursor has to be persisted. And it **yields**:
// while file-writing work (a scan, a re-tag) is running, the pass pauses. Both draw
// on the same limiter, and the one with a user attached wins.
package mirror

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aunefyren/autotaggerr/collection"
	"github.com/aunefyren/autotaggerr/events"
	"github.com/aunefyren/autotaggerr/files"
	"github.com/aunefyren/autotaggerr/logger"
	"github.com/aunefyren/autotaggerr/metadata"
	"github.com/aunefyren/autotaggerr/migration"
	"github.com/aunefyren/autotaggerr/models"
	"github.com/aunefyren/autotaggerr/modules"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// yieldPollInterval is how often a paused pass re-checks whether the file-writing
// work it yielded to has finished. Long enough to be free, short enough that a pass
// resumes promptly. A var so tests need not wait it out.
var yieldPollInterval = 15 * time.Second

// coldReleaseTTL is how long a release nobody owns stays fresh.
//
// Freshness is tiered by how much the collection actually cares. A release with
// files on disk drives the tags on those files, so it keeps the ordinary 7–14 day
// TTL. A release that is only in the catalogue — pulled in by following an artist,
// there to answer "what could I have" — is reference data, and re-reading it weekly
// spends the rate limit that owned releases need. Most of a followed artist's
// discography is this, so the saving is the difference between a pass that finishes
// overnight and one that does not.
var coldReleaseTTL = 30 * 24 * time.Hour

// Phase names, reported in Summary.Phase so a long pass is legible while it runs.
const (
	PhaseIdle          = ""
	PhaseArtists       = "artists"
	PhaseDiscographies = "discographies"
	PhaseEditions      = "editions"
	PhaseReleases      = "releases"
	PhasePaused        = "paused"
)

// Summary is the status of the current or most recent pass.
//
// Fetched and Fresh together are the useful pair: Fetched is what actually cost a
// rate-limit slot, Fresh is what the cache already had. A healthy steady state is
// almost all Fresh, and a pass that is mostly Fetched means the TTLs are shorter
// than the schedule.
type Summary struct {
	Running    bool       `json:"running"`
	Phase      string     `json:"phase,omitempty"`
	Title      string     `json:"title,omitempty"`
	StartedAt  *time.Time `json:"started_at,omitempty"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`

	// Total is how many entities this pass will consider; Done is how many it has
	// reached so far. Together they are the progress bar.
	Total int `json:"total"`
	Done  int `json:"done"`

	Fetched int `json:"fetched"`
	Fresh   int `json:"fresh"`
	Errors  int `json:"errors"`

	// ChangedReleases counts releases whose content differs from the cached copy.
	// Nothing here acts on that — it is the handover to the verbs that write files.
	ChangedReleases int `json:"changed_releases"`
	GoneReleases    int `json:"gone_releases"`
	Relinked        int `json:"relinked"`

	LastError string `json:"last_error,omitempty"`

	// Cached is the coverage the local mirror has right now, per entity kind. It is
	// meaningful between passes too, which is why it is not reset with the counters.
	Cached map[string]int `json:"cached,omitempty"`
}

// PhaseStat is one phase's share of a pass. A pass reads four kinds of entity at very
// different costs, and a single "1204 fetched" cannot say whether the four hours went
// on discographies or on release payloads.
type PhaseStat struct {
	Checked int `json:"checked"`
	Fetched int `json:"fetched"`
	Fresh   int `json:"fresh"`
	Errors  int `json:"errors"`
}

// Result is what a pass learned, handed to whoever is allowed to act on it.
type Result struct {
	Checked int
	Fetched int
	Fresh   int
	Errors  int

	// ChangedReleases are the release MBIDs whose payload differs from the copy the
	// cache held. The scan re-tags the files that use them; nothing in this package
	// does.
	ChangedReleases []string
	GoneReleases    int
	Relinked        int
	// PrunedGroups is album rows removed (or one artist's credit on them withdrawn)
	// because a complete discography this pass fetched no longer lists them — see
	// pruneDiscography.
	PrunedGroups int

	// Phases is the per-phase breakdown, keyed by the Phase* constants.
	Phases map[string]PhaseStat

	// LastError is the most recent per-entity failure, for the event's summary. The
	// full list is in Items; this is what a reader sees without opening them.
	LastError string

	// Items is the per-entity detail: which release changed, which entity is gone,
	// which one failed and why. The counters say twelve releases changed upstream;
	// these say which twelve, which is the whole handover to the verbs that write
	// files. Bounded at detailLimit; ItemsTotal is how many there would have been, so
	// the UI can say "showing 500 of 3120".
	Items      []models.EventItem
	ItemsTotal int

	// detailLimit caps Items. Carried on the Result rather than read from the Runner
	// because note is what enforces it and a Result is built without one in tests;
	// zero means the default, so a zero-valued Result still bounds itself.
	detailLimit int
}

// note records one entity's outcome as a detail row, keeping the count honest once the
// cap is reached so the reader is told it is seeing a subset rather than everything.
func (r *Result) note(item models.EventItem) {
	r.ItemsTotal++
	if len(r.Items) >= r.detailCap() {
		return
	}
	r.Items = append(r.Items, item)
}

// detailCap is detailLimit with the default applied, so an unset limit bounds rather
// than disables the cap.
func (r *Result) detailCap() int {
	if r.detailLimit < 1 {
		return models.DefaultEventDetailRetention
	}
	return r.detailLimit
}

// tally adds one entity's outcome to its phase's running total.
func (r *Result) tally(phase string, mutate func(*PhaseStat)) {
	if r.Phases == nil {
		r.Phases = map[string]PhaseStat{}
	}
	stat := r.Phases[phase]
	mutate(&stat)
	r.Phases[phase] = stat
}

// Scope is what one pass covers. Every entry is a list of MBIDs, so narrowing to a
// release-group later needs a constructor rather than new machinery.
//
// Force ignores the cache TTL. It is what a manual refresh means: a user who
// suspects a release is wrong is not helped by "it was checked recently, come back
// in a week". Scheduled passes leave it false and re-fetch only what has expired.
type Scope struct {
	Title    string
	Artists  []string // artist MBIDs — the entity and their discography
	Groups   []string // release-group MBIDs — the edition list
	Releases []string // release MBIDs — the full payload
	Force    bool
	Detail   map[string]any

	// Cold marks releases the collection does not own, which get a longer TTL after
	// they are read (see coldReleaseTTL).
	Cold map[string]bool
}

func (s Scope) size() int { return len(s.Artists)*2 + len(s.Groups) + len(s.Releases) }

// CollectionScope covers everything the collection refers to. This is the
// scheduled pass, and — with force — the "re-read every ID now" sweep.
//
// force ignores every cached copy. It is the same modifier ArtistScope always
// applies, at collection scope: there is no separate "verify identities" verb,
// because detecting a merge is not an activity of its own. Merges and deletions
// are recorded on the HTTP path by whatever fetch happens to see them, so any
// refresh that actually goes to the network finds them.
func CollectionScope(db *gorm.DB, force bool) (Scope, error) {
	scope := Scope{Title: "Metadata refresh", Force: force}
	if force {
		scope.Title = "Full metadata refresh"
	}
	if db == nil {
		return scope, nil
	}

	// The release set comes from collection.AllMBIDs, which unions the file index
	// with the owned-editions table. Reading only the editions table is what made a
	// collection refresh skip releases that files on disk actually point at.
	releaseIDs, artistIDs, err := collection.AllMBIDs(db)
	if err != nil {
		return scope, err
	}
	scope.Artists = artistIDs
	scope.Releases = releaseIDs

	retired, err := retiredGroups(db)
	if err != nil {
		return scope, err
	}

	var groups []models.CollectionReleaseGroup
	if err := db.Select("mb_id").Find(&groups).Error; err != nil {
		return scope, err
	}
	for _, g := range groups {
		if g.MBID != "" && !retired[g.MBID] {
			scope.Groups = append(scope.Groups, g.MBID)
		}
	}

	// Tiering only applies to an unforced pass: forcing is the user saying they do
	// not trust any cached copy, and honouring a long TTL then would be answering a
	// different question.
	if !force {
		var owned []models.CollectionRelease
		if err := db.Select("mb_id", "owned_tracks").Find(&owned).Error; err != nil {
			return scope, err
		}
		scope.Cold = map[string]bool{}
		for _, rel := range owned {
			if rel.MBID != "" && rel.OwnedTracks == 0 {
				scope.Cold[rel.MBID] = true
			}
		}
	}
	return scope, nil
}

// ArtistScope covers one artist: who they are, their discography, the editions of
// every release-group of theirs, and every release of theirs the collection holds.
//
// The edition lists are the reason this exists as a scope rather than as a
// bespoke function. The old per-artist refresh skipped them, so opening an album
// after refreshing its artist still blocked on the rate limiter — the exact stall
// the refresh was pressed to avoid.
//
// **force is off unless asked for.** This scope once forced unconditionally, on the
// reading that asking by hand means "check now" — which made the narrow button the
// expensive reading of words that mean the cheap thing everywhere else. What a user
// wants from pressing it is the artist brought up to date, and an unforced pass
// delivers that. So the default is unchanged; force is a separate, deliberate choice
// made in the same dialog every other surface uses.
//
// Forcing here is cheap in a way forcing the collection is not: one artist is their
// entity, their discography, the editions of their release-groups and their own
// releases — a few hundred rate-limited requests at worst, against hours for the
// collection. That is why it can be offered per artist at all.
func ArtistScope(db *gorm.DB, artistMBID string, force bool) (Scope, error) {
	var artist models.CollectionArtist
	if err := db.Where("mb_id = ?", artistMBID).First(&artist).Error; err != nil {
		return Scope{}, err
	}

	title := "Metadata refresh for " + artist.Name
	if force {
		// Named the way a forced collection pass is, so a queue entry and an event row
		// say which reading ran rather than leaving the two indistinguishable.
		title = "Full metadata refresh for " + artist.Name
	}
	scope := Scope{
		Title:   title,
		Artists: []string{artistMBID},
		Force:   force,
		Detail:  map[string]any{"artist": artist.Name, "artist_mb_id": artistMBID},
	}

	retired, err := retiredGroups(db)
	if err != nil {
		return scope, err
	}

	var groups []models.CollectionReleaseGroup
	if err := db.Select("mb_id").Where("artist_mb_id = ?", artistMBID).Find(&groups).Error; err != nil {
		return scope, err
	}
	for _, g := range groups {
		if g.MBID != "" && !retired[g.MBID] {
			scope.Groups = append(scope.Groups, g.MBID)
		}
	}

	var releases []models.CollectionRelease
	if err := db.Select("mb_id").Where("artist_mb_id = ?", artistMBID).Find(&releases).Error; err != nil {
		return scope, err
	}
	seen := map[string]bool{}
	for _, rel := range releases {
		if rel.MBID != "" && !seen[rel.MBID] {
			seen[rel.MBID] = true
			scope.Releases = append(scope.Releases, rel.MBID)
		}
	}

	// Wanted editions too, owned or not: a want pinned to an edition with no files
	// has no edition row, and is otherwise never fetched — so its merge is never seen
	// (see collection.AllMBIDs).
	var wanted []string
	if err := db.Model(&models.CollectionDesire{}).
		Where("artist_mb_id = ? AND release_mb_id <> ''", artistMBID).
		Distinct().Pluck("release_mb_id", &wanted).Error; err != nil {
		return scope, err
	}
	for _, id := range wanted {
		if !seen[id] {
			seen[id] = true
			scope.Releases = append(scope.Releases, id)
		}
	}
	return scope, nil
}

// LibraryScope covers everything one library's files point at: their releases, the
// release-groups and artists those belong to, and each artist's discography.
//
// Derived from the file index rather than from the collection tables, because a
// library is a set of *files* — the collection is aggregated across libraries and
// cannot say which of them a release came from.
//
// Honours the cache, like ArtistScope, and more obviously so: a library is
// collection-sized, so forcing one costs what forcing everything costs. It used to
// force, which meant the button beside *Scan* on the Libraries page was quietly the
// most expensive action in the app.
func LibraryScope(db *gorm.DB, libraryID uuid.UUID) (Scope, error) {
	var library models.Library
	if err := db.First(&library, "id = ?", libraryID).Error; err != nil {
		return Scope{}, err
	}

	scope := Scope{
		Title:  "Metadata refresh for " + library.Name,
		Detail: map[string]any{"library": library.Name, "library_id": libraryID.String()},
	}

	var releaseIDs []string
	if err := db.Model(&models.LibraryItem{}).
		Where("library_id = ? AND mb_release_id <> ''", libraryID).
		Distinct().Pluck("mb_release_id", &releaseIDs).Error; err != nil {
		return scope, err
	}
	if len(releaseIDs) == 0 {
		return scope, nil
	}
	scope.Releases = releaseIDs

	// The groups and artists behind those releases come from the collection's own
	// edition rows, which is the only place the release -> group -> artist chain is
	// recorded without re-reading MusicBrainz to find out.
	var editions []models.CollectionRelease
	if err := db.Select("mb_id", "release_group_mb_id", "artist_mb_id").
		Where("mb_id IN ?", releaseIDs).Find(&editions).Error; err != nil {
		return scope, err
	}
	groups := map[string]bool{}
	artists := map[string]bool{}
	for _, e := range editions {
		if e.ReleaseGroupMBID != "" {
			groups[e.ReleaseGroupMBID] = true
		}
		if e.ArtistMBID != "" {
			artists[e.ArtistMBID] = true
		}
	}
	retired, err := retiredGroups(db)
	if err != nil {
		return scope, err
	}
	for id := range groups {
		if !retired[id] {
			scope.Groups = append(scope.Groups, id)
		}
	}
	for id := range artists {
		scope.Artists = append(scope.Artists, id)
	}
	return scope, nil
}

// retiredGroups is the release-group MBIDs a pass must not ask about again: those
// with a confirmed deletion already on record.
//
// Recording a deletion is only half of not re-asking. Every scope is built from the
// collection's own rows, and a group whose retirement is *pending review* is still one
// of those rows — so without this the pass re-probes it, re-confirms it, and files a
// duplicate-suppressed migration every single night, which is the loop the deletion
// record was meant to close.
//
// Every status counts, including dismissed and failed. Those two mean "do not retire
// this row", which is a decision about the collection; neither is a claim that the ID
// resolves upstream, and re-reading it cannot produce a different answer.
func retiredGroups(db *gorm.DB) (map[string]bool, error) {
	var mbids []string
	if err := db.Model(&models.MusicbrainzMigration{}).
		Where("entity_type = ? AND kind = ?", models.MigrationEntityReleaseGroup, models.MigrationKindDeleted).
		Pluck("old_mb_id", &mbids).Error; err != nil {
		return nil, err
	}
	retired := make(map[string]bool, len(mbids))
	for _, id := range mbids {
		retired[id] = true
	}
	return retired, nil
}

// DueScope covers only cached releases whose TTL has elapsed. It is what a scan
// runs as its refresh stage: the cheap, incremental version that keeps a scheduled
// scan from re-reading the whole collection every night.
func DueScope(releases []string) Scope {
	return Scope{Title: "Metadata refresh", Releases: releases}
}

// Runner owns refresh execution and status. One instance is shared by the cron
// job, the API, and the scan's refresh stage.
type Runner struct {
	db *gorm.DB

	// meta is the MusicBrainz metadata source the warm pass fetches through.
	// Defaulted to the real source in NewRunner; a test can swap it for a fake.
	meta metadata.MetadataSource

	// yieldTo reports whether file-writing work is running. May be nil, in which
	// case a pass never yields.
	yieldTo func() bool

	// Activity retention: how many runs the feed keeps, and how many per-entity
	// detail rows one pass stores. Both come from the same config keys the processing
	// runner reads — the two write and prune the same tables, so holding different
	// figures would make the feed's depth depend on which verb ran last. Resolved
	// once in NewRunner rather than read per pass, so a config edit mid-pass cannot
	// move the cap the rows are already being counted against.
	eventRetention  int
	detailRetention int

	running atomic.Bool // drops overlapping passes
	jobMu   sync.Mutex  // serializes pass bodies

	statusMu sync.Mutex
	summary  Summary

	cancelMu sync.Mutex
	cancel   context.CancelFunc
}

// NewRunner builds a refresh runner. yieldTo may be nil. A zero-valued cfg is
// legitimate — every field it reads falls back to its default — so a test need not
// construct one.
func NewRunner(db *gorm.DB, yieldTo func() bool, cfg models.ConfigStruct) *Runner {
	return &Runner{
		db:              db,
		meta:            modules.NewMetadataSource(),
		yieldTo:         yieldTo,
		eventRetention:  retentionOrDefault(cfg.AutotaggerrEventRetention, models.DefaultEventRetention),
		detailRetention: retentionOrDefault(cfg.AutotaggerrEventDetailRetention, models.DefaultEventDetailRetention),
	}
}

// retentionOrDefault keeps a non-positive setting from disabling retention entirely.
// Zero would mean "keep nothing", which is never what an unset or mistyped value
// meant, and would silently empty the feed after the first run.
func retentionOrDefault(configured, fallback int) int {
	if configured < 1 {
		return fallback
	}
	return configured
}

// Status returns a copy of the current/last summary, with live cache-coverage
// counts folded in.
func (r *Runner) Status() Summary {
	r.statusMu.Lock()
	summary := r.summary
	r.statusMu.Unlock()

	cached := modules.MusicbrainzEntityCounts()
	cached["release"] = modules.MusicbrainzReleaseCacheSize()
	summary.Cached = cached
	return summary
}

// Running reports whether a pass is in progress.
func (r *Runner) Running() bool { return r.running.Load() }

// Cancel stops a running pass at the next entity boundary.
func (r *Runner) Cancel() {
	r.cancelMu.Lock()
	defer r.cancelMu.Unlock()
	if r.cancel != nil {
		r.cancel()
	}
}

// ErrAlreadyRunning is returned when a pass is asked for while one is in flight.
var ErrAlreadyRunning = fmt.Errorf("a metadata refresh is already running")

// RunCollection refreshes everything. force ignores every cached copy, which is
// what the "re-read every ID now" action asks for; the cron job leaves it off.
func (r *Runner) RunCollection(ctx context.Context, force bool) error {
	scope, err := CollectionScope(r.db, force)
	if err != nil {
		return err
	}
	_, err = r.Run(ctx, scope)
	return err
}

// Run executes a scope and blocks until it finishes. Overlapping calls are dropped
// rather than queued: a pass is idempotent and skips what is fresh, so a second
// would only compete for the same rate-limit budget.
func (r *Runner) Run(ctx context.Context, scope Scope) (Result, error) {
	if !r.running.CompareAndSwap(false, true) {
		logger.Log.Info("metadata refresh already running, dropping this trigger")
		return Result{}, ErrAlreadyRunning
	}
	defer r.running.Store(false)
	return r.run(ctx, scope)
}

// Start begins a pass in the background and returns as soon as it is under way.
// The guard is taken synchronously, before the goroutine starts, so an API caller
// gets a truthful "already running" instead of racing the pass it just asked for.
func (r *Runner) Start(ctx context.Context, scope Scope) error {
	if !r.running.CompareAndSwap(false, true) {
		return ErrAlreadyRunning
	}
	go func() {
		defer r.running.Store(false)
		if _, err := r.run(ctx, scope); err != nil {
			logger.Log.Warnf("metadata refresh failed: %s", err.Error())
		}
	}()
	return nil
}

// RunInline executes a scope without taking the pass guard or recording its own
// Activity event. It is for the scan's refresh stage, which already holds the
// file-writing guard and reports under its own event — taking the refresh guard
// there would also mean a scan could be blocked by a scheduled pass it is
// perfectly able to run alongside.
func (r *Runner) RunInline(ctx context.Context, scope Scope) Result {
	res, _ := r.execute(ctx, scope, false)
	return res
}

// RunStage is RunInline that records its own Activity event, owned by parent.
//
// A run's refresh stage used to report nothing: its counters went onto the run's event
// as an unrendered `details.refresh` blob, and the releases it found had changed
// upstream were reduced to a number. It is minutes of rate-limited work — often the
// first minutes of a run — so it gets a row of its own, with the same counters, phase
// breakdown and per-entity detail a pass the user started by hand records.
//
// Like RunInline it neither takes the pass guard nor publishes into the shared
// Summary: the run already holds the file-writing guard and is reporting its own
// progress.
func (r *Runner) RunStage(ctx context.Context, scope Scope, parent *models.Event) Result {
	started := time.Now()
	ev := events.BeginChild(r.db, parent, models.EventTypeMirror, scope.Title)
	res, cancelled := r.execute(ctx, scope, false)
	r.record(ev, started, time.Now(), scope, res, cancelled, scope.size(), res.Checked)
	return res
}

func (r *Runner) run(ctx context.Context, scope Scope) (Result, error) {
	r.jobMu.Lock()
	defer r.jobMu.Unlock()

	ctx, cancel := context.WithCancel(ctx)
	r.cancelMu.Lock()
	r.cancel = cancel
	r.cancelMu.Unlock()
	defer func() {
		cancel()
		r.cancelMu.Lock()
		r.cancel = nil
		r.cancelMu.Unlock()
	}()

	started := time.Now()
	r.setStatus(func(s *Summary) {
		*s = Summary{Running: true, StartedAt: &started, Phase: PhaseArtists, Title: scope.Title, Total: scope.size()}
	})

	event := events.Begin(r.db, models.EventTypeMirror, scope.Title)

	// Flush the pass's live Total/Done/Phase onto the event row so the Activity feed
	// draws a bar for a long refresh — the sweep especially, which runs for hours.
	// Stopped before finish so its Save keeps the last progress rather than racing it.
	stopProgress := events.StartProgress(r.db, event, r.Progress)
	res, cancelled := r.execute(ctx, scope, true)
	stopProgress()

	r.finish(event, started, scope, res, cancelled)
	return res, nil
}

// Progress reads the pass's live counters for the event-progress flusher. Phase names
// the stage; the scope title is already the event's Title, so Current is left empty
// here.
//
// Exported because the scan runner reports it too: a refresh queued as a job is what
// /scan/status describes while it runs, and reading the same counters is what keeps
// the status banner and the event row in the feed from telling two different stories.
// It is the cheap half of Status(), without the cache-coverage counts a poll does not
// need.
func (r *Runner) Progress() events.Progress {
	r.statusMu.Lock()
	defer r.statusMu.Unlock()
	return events.Progress{Total: r.summary.Total, Done: r.summary.Done, Phase: r.summary.Phase}
}

// execute is the pass body. track says whether to publish progress into the shared
// Summary — the scan's inline stage does not, because the scan is reporting its own.
func (r *Runner) execute(ctx context.Context, scope Scope, track bool) (Result, bool) {
	res := Result{detailLimit: r.detailRetention}

	type unit struct {
		entity string
		mbid   string
		phase  string
	}
	units := make([]unit, 0, scope.size())
	for _, id := range scope.Artists {
		units = append(units, unit{models.MBEntityArtist, id, PhaseArtists})
	}
	// Identity before catalogs before the heavy per-release payloads, so a pass cut
	// short still leaves a mirror that can name what it holds rather than one
	// sitting on release payloads for artists it cannot label.
	for _, id := range scope.Artists {
		units = append(units, unit{models.MBEntityDiscography, id, PhaseDiscographies})
	}
	for _, id := range scope.Groups {
		units = append(units, unit{models.MBEntityEditions, id, PhaseEditions})
	}
	for _, id := range scope.Releases {
		units = append(units, unit{entityRelease, id, PhaseReleases})
	}

	for _, u := range units {
		if err := r.waitForTurn(ctx, track); err != nil {
			return res, true
		}
		if track {
			r.setStatus(func(s *Summary) { s.Phase = u.phase })
		}
		r.refreshOne(u.entity, u.phase, u.mbid, scope.Force, scope.Cold[u.mbid], &res, track)
		if track {
			r.setStatus(func(s *Summary) { s.Done++ })
		}
	}

	// After the fetches, not during: anything above may have detected a redirect,
	// and the queue is drained once for the whole run.
	r.applyMigrations()
	return res, false
}

// pruneDiscography removes the artist's album rows MusicBrainz no longer lists, from
// the discography this pass just read.
//
// It used to happen only on a discography sync, which is per artist and pressed by
// hand — so an artist nobody synced kept albums merged away upstream forever. But the
// pass already fetches every collection artist's discography on its TTL, which is the
// one input pruning needs; the cost was never a fetch, only where the call was made.
// Every guard is PruneOrphanReleaseGroups' own: complete listings only, and nothing
// owned, listed by a manager, wanted or holding an edition is touched.
func (r *Runner) pruneDiscography(artistMBID string, groups []models.MusicBrainzArtistReleaseGroup, res *Result) {
	if r.db == nil {
		return
	}
	n, err := collection.PruneOrphanReleaseGroups(r.db, artistMBID, groups)
	if err != nil {
		logger.Log.Warnf("failed to prune albums MusicBrainz no longer lists for %s: %s", artistMBID, err.Error())
		return
	}
	if n > 0 {
		logger.Log.Infof("removed %d album row(s) MusicBrainz no longer lists for artist %s", n, artistMBID)
		res.PrunedGroups += n
	}
}

// entityRelease is the cache namespace for a full release payload. It is not one of
// the models.MBEntity* constants because releases have their own table, but a pass
// treats it as a fourth kind.
const entityRelease = "release"

func (r *Runner) refreshOne(entity, phase, mbid string, force, cold bool, res *Result, track bool) {
	res.Checked++
	res.tally(phase, func(p *PhaseStat) { p.Checked++ })

	if !force && r.fresh(entity, mbid) {
		res.Fresh++
		res.tally(phase, func(p *PhaseStat) { p.Fresh++ })
		if track {
			r.setStatus(func(s *Summary) { s.Fresh++ })
		}
		return
	}

	// Forcing has to reach past the *lookup's own* cache check, not just this one:
	// GetMusicBrainzArtist and friends consult the cache themselves, so skipping the
	// gate above is not enough to make a request happen. Expiring rather than
	// deleting keeps the stale copy as a fallback if the refetch then fails.
	if force {
		switch entity {
		case models.MBEntityArtist, models.MBEntityDiscography, models.MBEntityEditions:
			modules.MusicbrainzExpireEntity(entity, mbid)
		}
	}

	var err error
	var outcome releaseOutcome
	switch entity {
	case models.MBEntityArtist:
		_, err = r.meta.GetArtist(mbid)
	case models.MBEntityDiscography:
		var groups []models.MusicBrainzArtistReleaseGroup
		var complete bool
		groups, complete, err = modules.GetArtistDiscography(mbid)
		if err == nil && complete {
			r.pruneDiscography(mbid, groups, res)
		}
	case models.MBEntityEditions:
		_, err = r.meta.GetReleaseGroupReleases(mbid)
	case entityRelease:
		outcome, err = r.refreshRelease(mbid, res, track)
		if err == nil && cold {
			modules.MusicbrainzExtendExpiry(mbid, coldReleaseTTL)
		}
	}

	if _, _, gone := modules.GoneEntity(err); gone {
		// Gone is what a refresh is partly there to discover, not a failure to
		// report. The migration row was recorded at the point of the 404.
		logger.Log.Infof("%s no longer exists upstream, queued as a migration: %s", entity, mbid)
		res.Fetched++
		res.tally(phase, func(p *PhaseStat) { p.Fetched++ })
		res.note(models.EventItem{Path: mbid, Kind: models.EventItemKindEntity, Status: models.EventItemStatusGone, Phase: phase})
		if track {
			r.setStatus(func(s *Summary) { s.Fetched++ })
		}
		return
	}
	if err != nil {
		message := fmt.Sprintf("%s %s: %s", entity, mbid, err.Error())
		logger.Log.Warnf("metadata refresh failed for %s", message)
		res.Errors++
		res.LastError = message
		res.tally(phase, func(p *PhaseStat) { p.Errors++ })
		res.note(models.EventItem{Path: mbid, Kind: models.EventItemKindEntity, Status: models.EventItemStatusError, Phase: phase, Error: err.Error()})
		if track {
			r.setStatus(func(s *Summary) {
				s.Errors++
				s.LastError = message
			})
		}
		return
	}

	res.Fetched++
	res.tally(phase, func(p *PhaseStat) { p.Fetched++ })

	// One row per entity, not one per thing that happened to it: a release can both
	// change and move release-group, and two rows for one MBID would be read as two
	// releases. The more consequential outcome wins — a changed payload is what the
	// file-writing verbs act on, a re-link rewrites a row here and nothing else.
	switch {
	case outcome.gone:
		res.note(models.EventItem{Path: mbid, Kind: models.EventItemKindEntity, Status: models.EventItemStatusGone, Phase: phase})
	case outcome.changed:
		res.note(models.EventItem{Path: mbid, Kind: models.EventItemKindEntity, Status: models.EventItemStatusRefreshed, Phase: phase})
	case outcome.relinked:
		res.note(models.EventItem{Path: mbid, Kind: models.EventItemKindEntity, Status: models.EventItemStatusRelinked, Phase: phase})
	}

	if track {
		r.setStatus(func(s *Summary) { s.Fetched++ })
	}
}

// releaseOutcome is what happened to one release, so the caller can record a single
// detail row for it rather than one per counter it bumped.
type releaseOutcome struct {
	gone     bool
	changed  bool
	relinked bool
}

// refreshRelease force-fetches one release and records what changed about it.
//
// Releases go through the drift-aware fetch rather than the cache-aware one
// because a content hash cannot be compared against a copy that was never re-read.
// The *result* of that comparison is reported, not acted on — re-tagging the files
// of a changed release is the scan's job.
func (r *Runner) refreshRelease(mbID string, res *Result, track bool) (releaseOutcome, error) {
	var outcome releaseOutcome

	fresh, changed, err := modules.RefreshMusicBrainzRelease(mbID)
	if err != nil {
		// A release that is *gone* is an answer, not a failure, and must not be
		// retried on every subsequent pass. The migration row was recorded at the
		// point of the 404.
		if _, _, gone := modules.GoneEntity(err); gone {
			res.GoneReleases++
			outcome.gone = true
			if track {
				r.setStatus(func(s *Summary) { s.GoneReleases++ })
			}
			logger.Log.Infof("release no longer exists upstream, queued as a migration: %s", mbID)
			return outcome, nil
		}
		return outcome, err
	}

	// A release can move between release-groups without any of its own content
	// changing, so this is checked outside the changed-gate. Re-linking rewrites a
	// row, not a file, so it belongs to the refresh verb.
	if r.db != nil {
		if relinked, relinkErr := migration.RelinkRelease(r.db, mbID, fresh.ReleaseGroup.ID); relinkErr != nil {
			logger.Log.Warnf("failed to re-link release %s: %s", mbID, relinkErr.Error())
		} else if relinked {
			res.Relinked++
			outcome.relinked = true
			if track {
				r.setStatus(func(s *Summary) { s.Relinked++ })
			}
		}
	}

	if changed {
		res.ChangedReleases = append(res.ChangedReleases, mbID)
		outcome.changed = true
		if track {
			r.setStatus(func(s *Summary) { s.ChangedReleases++ })
		}
		logger.Log.Infof("release changed upstream: %s", mbID)
	}
	return outcome, nil
}

func (r *Runner) fresh(entity, mbid string) bool {
	if entity == entityRelease {
		return modules.MusicbrainzReleaseFresh(mbid)
	}
	return modules.MusicbrainzEntityFresh(entity, mbid)
}

// applyMigrations drains the pending MusicBrainz migration queue at a pass
// boundary, the same way a scan does.
func (r *Runner) applyMigrations() {
	if r.db == nil {
		return
	}
	if _, err := migration.ProcessPending(r.db, migration.PolicyFromConfig(files.ConfigFile)); err != nil {
		logger.Log.Warnf("failed to process MusicBrainz migrations: %s", err.Error())
	}
}

// waitForTurn blocks while file-writing work holds the rate-limit budget, and
// returns an error once the context is cancelled. Polling rather than signalling:
// the thing being waited on is another package's boolean, and a poll every fifteen
// seconds is free next to the one-request-per-second work it is pacing.
func (r *Runner) waitForTurn(ctx context.Context, track bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if r.yieldTo == nil || !r.yieldTo() {
		return nil
	}

	if track {
		r.setStatus(func(s *Summary) { s.Phase = PhasePaused })
	}
	logger.Log.Debug("metadata refresh yielding to file-writing work")

	ticker := time.NewTicker(yieldPollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			if !r.yieldTo() {
				return nil
			}
		}
	}
}

func (r *Runner) setStatus(mutate func(*Summary)) {
	r.statusMu.Lock()
	defer r.statusMu.Unlock()
	mutate(&r.summary)
}

// finish closes out a standalone pass: the shared Summary goes idle, and the event is
// written.
func (r *Runner) finish(ev *models.Event, started time.Time, scope Scope, res Result, cancelled bool) {
	finished := time.Now()

	r.statusMu.Lock()
	r.summary.Running = false
	r.summary.Phase = PhaseIdle
	r.summary.FinishedAt = &finished
	summary := r.summary
	r.statusMu.Unlock()

	r.record(ev, started, finished, scope, res, cancelled, summary.Total, summary.Done)
}

// record writes a pass's outcome onto its event.
//
// Split from finish because a pass running as a **stage of a larger run** has no
// shared Summary to read its totals from, and must not touch the one there is: the
// run is publishing its own progress, and a stage that reset the metadata runner's
// status would make /mirror/status describe a pass nobody started.
func (r *Runner) record(ev *models.Event, started, finished time.Time, scope Scope, res Result, cancelled bool, total, done int) {
	line := summaryLine(res, finished.Sub(started))
	if cancelled {
		line = "stopped early — " + line
	}

	details := map[string]any{
		"total":            total,
		"done":             done,
		"fetched":          res.Fetched,
		"fresh":            res.Fresh,
		"errors":           res.Errors,
		"changed_releases": len(res.ChangedReleases),
		"gone_releases":    res.GoneReleases,
		"relinked":         res.Relinked,
		"pruned_groups":    res.PrunedGroups,
		"cancelled":        cancelled,
		// Which phase the time went on. A pass reads four kinds of entity at very
		// different costs, and one total cannot say whether the hours were
		// discographies or release payloads.
		"phases": phaseDetails(res),
		// The pair the reader needs to tell "500 rows" from "500 of 3120".
		"detail": map[string]any{
			"recorded": len(res.Items),
			"total":    res.ItemsTotal,
			"limit":    res.detailCap(),
		},
	}
	if res.LastError != "" {
		details["last_error"] = res.LastError
	}
	for k, v := range scope.Detail {
		details[k] = v
	}

	// Fetched and Fresh are the pair worth reading, so they lead. Changed upstream is
	// the one the file-writing verbs act on, which is what makes it notable rather
	// than just another figure.
	ev.Stats = []models.EventStat{
		{Label: "Entities checked", Value: res.Checked},
		{Label: "Fetched", Value: res.Fetched},
		{Label: "Already cached", Value: res.Fresh, Kind: models.EventStatMuted},
		{Label: "Changed upstream", Value: len(res.ChangedReleases), Kind: models.EventStatNotable, Filter: models.EventItemStatusRefreshed},
		{Label: "Gone upstream", Value: res.GoneReleases, Filter: models.EventItemStatusGone},
		{Label: "Re-linked", Value: res.Relinked, Filter: models.EventItemStatusRelinked},
		{Label: "Albums pruned", Value: res.PrunedGroups, Kind: models.EventStatNotable},
		{Label: "Failed", Value: res.Errors, Kind: models.EventStatBad, Filter: models.EventItemStatusError},
	}

	// The per-entity rows, written in one batch after the pass rather than as each
	// entity is read — a pass would otherwise interleave single inserts with the
	// rate-limited fetches it is pacing. Before Finish, so a reader that sees the
	// event closed finds its detail already there.
	events.AddItems(r.db, ev, res.Items)

	// Errors are per-entity and the pass carried on regardless, so a pass that hit
	// some is still an "ok" outcome with a count — not a failed job.
	events.Finish(r.db, ev, models.EventStatusOK, line, details)
	events.Prune(r.db, r.eventRetention)
}

// phaseDetails renders the per-phase breakdown for the event payload, in the order a
// pass walks them rather than a map's arbitrary one — the order is itself information
// (identity before catalogs before payloads), and a reader should not have to know it
// to lay the section out.
func phaseDetails(res Result) []map[string]any {
	order := []string{PhaseArtists, PhaseDiscographies, PhaseEditions, PhaseReleases}
	out := make([]map[string]any, 0, len(order))
	for _, phase := range order {
		stat, ok := res.Phases[phase]
		if !ok || stat.Checked == 0 {
			continue
		}
		out = append(out, map[string]any{
			"phase":   phase,
			"checked": stat.Checked,
			"fetched": stat.Fetched,
			"fresh":   stat.Fresh,
			"errors":  stat.Errors,
		})
	}
	return out
}

func summaryLine(res Result, took time.Duration) string {
	line := fmt.Sprintf("%d entities — %d fetched, %d already cached", res.Checked, res.Fetched, res.Fresh)
	if len(res.ChangedReleases) > 0 {
		line += fmt.Sprintf(", %d release(s) changed upstream", len(res.ChangedReleases))
	}
	if res.PrunedGroups > 0 {
		line += fmt.Sprintf(", %d album(s) MusicBrainz no longer lists pruned", res.PrunedGroups)
	}
	if res.Errors > 0 {
		line += fmt.Sprintf(", %d failed", res.Errors)
	}
	return line + fmt.Sprintf(" (%s)", took.Round(time.Second))
}
