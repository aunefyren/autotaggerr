package process

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/aunefyren/autotaggerr/collection"
	"github.com/aunefyren/autotaggerr/components"
	"github.com/aunefyren/autotaggerr/events"
	"github.com/aunefyren/autotaggerr/logger"
	"github.com/aunefyren/autotaggerr/models"
	"github.com/aunefyren/autotaggerr/modules"
	"github.com/aunefyren/autotaggerr/utilities"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// File import: loose files into a library.
//
// The person importing does what folder attach asks of them — picks the release and
// reviews the file → track mapping — and the import adds where each file goes, from
// the library's naming templates (modules.RenderLibraryPath). What lands is a pinned,
// tagged library item, exactly what a manual attach would have produced had the file
// already been in the library: the identity is a person's decision, so it is pinned,
// and a file whose tags fail to write is still imported and indexed (the next Process
// tags it), because moving it back would be the worse surprise.
//
// Planning is separate from doing, and the plan is made twice: once for the review,
// and again by the job when it runs, because the library may have changed while the
// job waited in the queue. A replacement is only ever of something the reviewer saw.

// PhaseImporting is the import job's file stage.
const PhaseImporting = "importing"

// MaxImportFiles bounds one import: one album, or a boxed set, at a time — the same
// bound as a bulk attach, for the same reason.
const MaxImportFiles = 200

// Why a planned file cannot simply be placed at its target.
const (
	// ImportConflictExists: a file is already at the target path.
	ImportConflictExists = "exists"
	// ImportConflictDuplicate: the library already holds this track of this edition,
	// at another path — an upgrade, typically, from MP3 to FLAC.
	ImportConflictDuplicate = "duplicate"
	// ImportConflictClash: two files of this import render the same target. Unlike
	// the other two it cannot be resolved by replacing: one of the two mappings is
	// wrong, and the review has to fix it.
	ImportConflictClash = "clash"
	// ImportConflictOtherEdition: the album folder this file renders into already
	// holds files of a different edition. The layout reads one folder as one edition —
	// Lidarr's lookups, folder attach and the disc guard all do — so mixing two in it
	// is never right, and the row's Replace cannot fix it: replacing the same-named
	// tracks would still leave the old edition's other tracks behind. The fix is to
	// replace that edition whole (ImportReview, when it is the same album), an album
	// folder template that tells editions apart, or removing the other edition first.
	ImportConflictOtherEdition = "other_edition"
	// ImportConflictUnidentified: the album folder holds audio files Autotaggerr has
	// not identified — never processed, or unmatched — so their edition is unknown.
	// Blocking for the reason other_edition blocks, since they may well be another
	// edition; the fix is to process the library so they are known (then the check is
	// other_edition or nothing), or to remove them.
	ImportConflictUnidentified = "unidentified"
)

// ImportRow is one file of an import: where it is, which track it is, and where it
// will go. An empty MBReleaseTrackID is a skip.
type ImportRow struct {
	Source           string `json:"source"`
	MBReleaseTrackID string `json:"mb_release_track_id"`
	TrackNumber      string `json:"track_number,omitempty"`
	TrackTitle       string `json:"track_title,omitempty"`
	Medium           int    `json:"medium,omitempty"`
	How              string `json:"how,omitempty"`

	// Target is the absolute path the file will have; TargetRel the same relative to
	// the library root, with forward slashes, for display.
	Target    string `json:"target,omitempty"`
	TargetRel string `json:"target_rel,omitempty"`
	Conflict  string `json:"conflict,omitempty"`
	// ConflictDetail names what is in the way when the conflict itself does not say:
	// for other_edition, which edition the folder already holds; for unidentified, how
	// many files.
	ConflictDetail string `json:"conflict_detail,omitempty"`
	// ConflictReleases are, for other_edition, the MusicBrainz releases already in the
	// album folder.
	ConflictReleases []string `json:"conflict_releases,omitempty"`
	// Replaces is every file importing this row removes: the one at Target, and any
	// indexed copy of the same track elsewhere in the library.
	Replaces []string `json:"replaces,omitempty"`
	// Replace is the reviewer's consent to Replaces. A row with a conflict and without
	// it is not imported.
	Replace bool   `json:"replace,omitempty"`
	Error   string `json:"error,omitempty"`
}

func (row ImportRow) skipped() bool { return strings.TrimSpace(row.MBReleaseTrackID) == "" }

// ImportPlan is a reviewed import, ready to queue.
type ImportPlan struct {
	Library models.Library
	Release models.MusicBrainzReleaseResponse
	// Root is the source path the files were found under. Empty folders left by a
	// move are removed up to it, never above it and never it.
	Root string
	Mode modules.TransferMode
	Rows []ImportRow
	// Download is the download the files came from, when they came from one. Its
	// album is marked queued here and settled when the job ends.
	Download *ImportDownload
	// Auto marks an import nobody reviewed: auto-import queued it because the files'
	// own tags decided everything a review would have.
	Auto bool
	// ReleaseGroup is the download's release group, as the review confirmed it ("" for
	// none). Recorded on every imported file, and what {Release Group} renders.
	ReleaseGroup string
	// ReplaceEditions are other editions of this album the reviewer chose to replace
	// (ImportReview.Replacing), and EditionFiles their files as the plan saw them: the
	// job refuses to delete any file of theirs that is not among these.
	ReplaceEditions []string
	EditionFiles    []string
}

// ImportEdition is another edition of the album being imported that the library
// already holds — what a reviewer may choose to replace.
type ImportEdition struct {
	MBReleaseID string `json:"mb_release_id"`
	Label       string `json:"label"`
	// Files are the edition's indexed files in this library, absolute; Folders the
	// folders they are in, relative to the library root, with forward slashes.
	Files   []string `json:"files"`
	Folders []string `json:"folders"`
	// SharesFolder: some of its files are in an album folder this import writes into,
	// so under the library's naming the two cannot both be kept.
	SharesFolder bool `json:"shares_folder"`
}

// ImportReview is an import planned with the album-level decision made: the rows,
// every other edition of the album the library holds, and which of them the import
// replaces.
type ImportReview struct {
	Rows      []ImportRow
	Editions  []ImportEdition
	Replacing []string
}

// ReplacingFiles is every file of the editions being replaced.
func (rv ImportReview) ReplacingFiles() []string {
	replacing := map[string]bool{}
	for _, id := range rv.Replacing {
		replacing[id] = true
	}
	var files []string
	for _, edition := range rv.Editions {
		if replacing[edition.MBReleaseID] {
			files = append(files, edition.Files...)
		}
	}
	return files
}

// ProposeImport maps sources onto a release's tracks by the folder-attach mapper and
// plans where each would go. It writes nothing.
func (r *Runner) ProposeImport(library models.Library, release models.MusicBrainzReleaseResponse, releaseGroup string, sources []string) []ImportRow {
	proposed := modules.MapFilesToTracks(sources, modules.ReleaseTracks(release))
	rows := make([]ImportRow, len(sources))
	for i, source := range sources {
		rows[i] = ImportRow{Source: source, MBReleaseTrackID: proposed[i].TrackID, How: proposed[i].How}
	}
	return r.PlanImport(library, release, releaseGroup, rows)
}

// PlanImport works out, for rows whose track is already chosen, where each file goes
// and what is in the way. It keeps each row's Replace and reads nothing but the disk
// and the index.
func (r *Runner) PlanImport(library models.Library, release models.MusicBrainzReleaseResponse, releaseGroup string, rows []ImportRow) []ImportRow {
	return r.planImport(library, release, releaseGroup, rows, nil, nil)
}

// ReviewImport plans rows as PlanImport does, finds every other edition of the album
// the library holds, and — for those of them named in replace — plans again as though
// they were gone: their files are no conflict, since the import removes them whole.
// A release in replace that is not another edition of this album here is ignored, so
// a replacement is only ever of something the review offered.
func (r *Runner) ReviewImport(library models.Library, release models.MusicBrainzReleaseResponse, releaseGroup string, rows []ImportRow, replace []string) ImportReview {
	planned := r.PlanImport(library, release, releaseGroup, rows)
	review := ImportReview{Rows: planned, Editions: r.otherEditions(library, release, planned)}
	if len(replace) == 0 || len(review.Editions) == 0 {
		return review
	}
	wanted := map[string]bool{}
	for _, id := range replace {
		wanted[strings.TrimSpace(id)] = true
	}
	replacing := map[string]bool{}
	files := map[string]bool{}
	for _, edition := range review.Editions {
		if !wanted[edition.MBReleaseID] {
			continue
		}
		replacing[edition.MBReleaseID] = true
		review.Replacing = append(review.Replacing, edition.MBReleaseID)
		for _, f := range edition.Files {
			files[f] = true
		}
	}
	if len(replacing) > 0 {
		review.Rows = r.planImport(library, release, releaseGroup, rows, replacing, files)
	}
	return review
}

// planImport is PlanImport with editions being replaced: replacing are their release
// IDs, which no longer count as another edition in the folder, and replacingFiles
// their files, which no longer count as in the way at a target.
func (r *Runner) planImport(library models.Library, release models.MusicBrainzReleaseResponse, releaseGroup string, rows []ImportRow, replacing, replacingFiles map[string]bool) []ImportRow {
	naming := components.TaggerForLibrary(r.db, library).Naming()
	readsAudio := modules.NamingUsesAudio(naming)
	// Who holds the folders this release would render into: with a conflict template,
	// a folder another artist or edition already holds is not this import's to share.
	// The editions being replaced hold nothing — they are leaving.
	occupancy := components.NewLibraryOccupancy(r.db, library, naming, replacing)
	releaseGroup = strings.TrimSpace(releaseGroup)
	planned := make([]ImportRow, len(rows))
	byTarget := map[string]int{}
	// One answer per album folder: an import is one release, so this is almost always
	// a single query.
	folderEditions := map[string][]string{}
	// The album folder of each row the index found no other edition in, for the
	// unidentified-files check, which needs every target first.
	albumDirs := make([]string, len(rows))

	for i, in := range rows {
		row := ImportRow{Source: in.Source, MBReleaseTrackID: strings.TrimSpace(in.MBReleaseTrackID), How: in.How, Replace: in.Replace}
		planned[i] = row
		if row.skipped() {
			continue
		}
		track, found := modules.FindReleaseTrack(release, row.MBReleaseTrackID)
		if !found {
			planned[i].Error = "mapped to a track that is not part of this release"
			continue
		}
		row.TrackNumber, row.TrackTitle, row.Medium = track.Number, track.Title, track.Medium

		// The source's audio, read before it moves; the release group the review set,
		// which is always known here — an import is where it is decided.
		path, err := modules.RenderLibraryPathIn(naming, release, track.TrackID, modules.NamingFileFor(row.Source, readsAudio, &releaseGroup), occupancy)
		if err != nil {
			row.Error = err.Error()
			planned[i] = row
			continue
		}
		row.Target = filepath.Join(library.Path, path.Rel())
		row.TargetRel = filepath.ToSlash(path.Rel())

		// Compared without case: on a case-insensitive filesystem two targets that
		// differ only in case are one file, and over-reporting a clash costs a skip
		// where under-reporting it costs a file.
		byTarget[strings.ToLower(row.Target)]++

		if _, err := os.Lstat(row.Target); err == nil && !replacingFiles[row.Target] {
			row.Conflict = ImportConflictExists
			row.Replaces = append(row.Replaces, row.Target)
		}
		var others []string
		r.db.Model(&models.LibraryItem{}).
			Where("library_id = ? AND mb_release_track_id = ? AND path <> ?", library.ID, track.TrackID, row.Target).
			Order("path").Pluck("path", &others)
		if len(others) > 0 {
			if row.Conflict == "" {
				row.Conflict = ImportConflictDuplicate
			}
			row.Replaces = append(row.Replaces, others...)
		}

		albumDir := filepath.Join(library.Path, path.Artist, path.Album)
		others, seen := folderEditions[albumDir]
		if !seen {
			for _, id := range r.editionsIn(library, albumDir, release.ID) {
				if !replacing[id] {
					others = append(others, id)
				}
			}
			folderEditions[albumDir] = others
		}
		if len(others) > 0 {
			// Outranks exists and duplicate: consenting to either would replace some
			// of the other edition's files and leave the rest mixed in with these.
			row.Conflict = ImportConflictOtherEdition
			row.ConflictDetail = editionLabel(others[0])
			row.ConflictReleases = others
		} else {
			albumDirs[i] = albumDir
		}
		planned[i] = row
	}

	// Unidentified files only matter where they would stay: one at a target of this
	// import is that row's exists conflict, which Replace settles without leaving
	// anything mixed in.
	folderUnknown := map[string]int{}
	for i := range planned {
		dir := albumDirs[i]
		if dir == "" || planned[i].Target == "" {
			continue
		}
		unknown, seen := folderUnknown[dir]
		if !seen {
			unknown = 0
			for _, p := range r.unidentifiedIn(dir) {
				if byTarget[strings.ToLower(p)] == 0 {
					unknown++
				}
			}
			folderUnknown[dir] = unknown
		}
		if unknown > 0 {
			planned[i].Conflict = ImportConflictUnidentified
			planned[i].ConflictDetail = fmt.Sprintf("%d %s", unknown, pluralFiles(unknown))
		}
	}

	for i := range planned {
		if planned[i].Target != "" && byTarget[strings.ToLower(planned[i].Target)] > 1 {
			planned[i].Conflict = ImportConflictClash
		}
	}
	return planned
}

// editionsIn lists the releases other than releaseID the library indexes inside an
// album folder, in MBID order. Only indexed files are known; a folder holding files
// Autotaggerr has never processed is not caught here.
func (r *Runner) editionsIn(library models.Library, albumDir, releaseID string) []string {
	prefix := albumDir + string(filepath.Separator)
	var others []string
	// A prefix compare rather than LIKE, so a % or _ in a folder name is not a wildcard.
	r.db.Model(&models.LibraryItem{}).
		Where("library_id = ? AND mb_release_id <> '' AND mb_release_id <> ?", library.ID, releaseID).
		Where("SUBSTR(path, 1, ?) = ?", utf8.RuneCountInString(prefix), prefix).
		Distinct().Order("mb_release_id").Pluck("mb_release_id", &others)
	return others
}

// otherEditions lists the other editions of release's album that the library holds:
// those the collection knows of, and those planned rows found in their album folder
// that belong to the same release-group. A release in the folder from another album
// altogether is not offered — replacing it would delete an album nobody asked about —
// and so stays an other_edition conflict.
func (r *Runner) otherEditions(library models.Library, release models.MusicBrainzReleaseResponse, planned []ImportRow) []ImportEdition {
	group := release.ReleaseGroup.ID
	if group == "" {
		return nil
	}
	inFolder := map[string]bool{}
	for _, row := range planned {
		for _, id := range row.ConflictReleases {
			inFolder[id] = true
		}
	}
	var candidates []string
	// The collection is re-derived after every import and process, so it knows the
	// editions in other folders; the rows know the ones in this import's way, which
	// the collection may not have caught up with yet.
	r.db.Model(&models.CollectionReleaseCopy{}).
		Where("library_id = ? AND release_group_mb_id = ? AND release_mb_id <> ?", library.ID, group, release.ID).
		Order("release_mb_id").Pluck("release_mb_id", &candidates)
	seen := map[string]bool{}
	for _, id := range candidates {
		seen[id] = true
	}
	for id := range inFolder {
		if !seen[id] {
			if rg, ok := modules.CachedReleaseGroupID(id); ok && rg == group {
				candidates = append(candidates, id)
				seen[id] = true
			}
		}
	}

	var editions []ImportEdition
	for _, id := range candidates {
		edition := ImportEdition{MBReleaseID: id, Label: editionLabel(id), SharesFolder: inFolder[id]}
		r.db.Model(&models.LibraryItem{}).Where("library_id = ? AND mb_release_id = ?", library.ID, id).
			Order("path").Pluck("path", &edition.Files)
		if len(edition.Files) == 0 {
			continue // the collection had not caught up with its removal
		}
		folders := map[string]bool{}
		for _, f := range edition.Files {
			rel, err := filepath.Rel(library.Path, filepath.Dir(f))
			if err != nil {
				rel = filepath.Dir(f)
			}
			if rel = filepath.ToSlash(rel); !folders[rel] {
				folders[rel] = true
				edition.Folders = append(edition.Folders, rel)
			}
		}
		editions = append(editions, edition)
	}
	return editions
}

// editionLabel names a release for a sentence: "Album (2011, GB, remaster)".
func editionLabel(id string) string {
	cached, ok := modules.CachedRelease(id)
	if !ok {
		return "another edition (" + id + ")"
	}
	parts := []string{}
	for _, p := range []string{modules.YearOf(cached.Date), cached.Country, cached.Disambiguation} {
		if p != "" {
			parts = append(parts, p)
		}
	}
	if len(parts) == 0 {
		return cached.Title
	}
	return cached.Title + " (" + strings.Join(parts, ", ") + ")"
}

// unidentifiedIn lists the audio files in an album folder, disc folders included,
// that the index does not identify: never processed, or processed and unmatched. The
// index alone (otherEditionIn) cannot see a folder Autotaggerr has never processed, so
// this reads the disk — which says the files are there but not which edition they are.
// A folder that does not exist yet holds nothing.
func (r *Runner) unidentifiedIn(albumDir string) []string {
	var paths []string
	_ = filepath.WalkDir(albumDir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if !d.IsDir() && modules.IsSupportedAudioFile(p) {
			paths = append(paths, p)
		}
		return nil
	})
	if len(paths) == 0 {
		return nil
	}
	identified := map[string]bool{}
	for start := 0; start < len(paths); start += 500 {
		end := min(start+500, len(paths))
		var chunk []string
		r.db.Model(&models.LibraryItem{}).Where("path IN ? AND mb_release_id <> ''", paths[start:end]).
			Pluck("path", &chunk)
		for _, p := range chunk {
			identified[p] = true
		}
	}
	var out []string
	for _, p := range paths {
		if !identified[p] {
			out = append(out, p)
		}
	}
	return out
}

func pluralFiles(n int) string {
	if n == 1 {
		return "file"
	}
	return "files"
}

func unidentifiedMessage(row ImportRow) string {
	return fmt.Sprintf("%s goes into a folder that already holds %s Autotaggerr has not identified, so their edition is unknown — process the library so they are identified, or remove them first",
		filepath.Base(row.Source), row.ConflictDetail)
}

func otherEditionMessage(row ImportRow) string {
	return fmt.Sprintf("%s goes into a folder that already holds %s — replace that edition, set an album folder conflict template such as {Album Title} ({Release Year}) [{Edition MbId}] in the tagger profile, or remove that edition first",
		filepath.Base(row.Source), row.ConflictDetail)
}

// ErrImportNotReady is a plan with a row that cannot be imported as it stands.
var ErrImportNotReady = errors.New("the import has unresolved rows")

// CheckImportPlan reports the first row that blocks the import: a planning error, a
// clash, or a conflict the reviewer did not agree to replace.
func CheckImportPlan(rows []ImportRow) error {
	files := 0
	for _, row := range rows {
		if row.skipped() {
			continue
		}
		files++
		name := filepath.Base(row.Source)
		switch {
		case row.Error != "":
			return fmt.Errorf("%w: %s — %s", ErrImportNotReady, name, row.Error)
		case row.Conflict == ImportConflictClash:
			return fmt.Errorf("%w: %s goes to the same place as another file — fix the mapping or skip one", ErrImportNotReady, name)
		case row.Conflict == ImportConflictOtherEdition:
			return fmt.Errorf("%w: %s", ErrImportNotReady, otherEditionMessage(row))
		case row.Conflict == ImportConflictUnidentified:
			return fmt.Errorf("%w: %s", ErrImportNotReady, unidentifiedMessage(row))
		case row.Conflict != "" && !row.Replace:
			return fmt.Errorf("%w: %s would replace %s — choose Replace or skip it", ErrImportNotReady, name, strings.Join(row.Replaces, ", "))
		}
	}
	if files == 0 {
		return fmt.Errorf("%w: every file is skipped", ErrImportNotReady)
	}
	if files > MaxImportFiles {
		return fmt.Errorf("import at most %d files at a time", MaxImportFiles)
	}
	return nil
}

// Import queues a reviewed import. The plan must pass CheckImportPlan.
func (r *Runner) Import(plan ImportPlan) error {
	if err := CheckImportPlan(plan.Rows); err != nil {
		return err
	}
	if err := checkImportSpace(plan.Library, plan.Rows, plan.Mode); err != nil {
		return err
	}
	if plan.Download != nil {
		// Checked and marked under one lock, so two imports of one album cannot both
		// pass the check.
		r.downloadMu.Lock()
		err := r.checkImportDownload(plan)
		if err == nil {
			r.setDownloadGroupLocked(*plan.Download, models.DownloadGroupQueued)
		}
		r.downloadMu.Unlock()
		if err != nil {
			return err
		}
	}
	title := importTitle(plan)
	r.enqueue(job{jobImport, "import:" + uuid.NewString(), title, func() { r.importNow(plan, title) }})
	return nil
}

// ErrImportNoSpace is an import the library's filesystem cannot hold.
var ErrImportNoSpace = errors.New("not enough free space in the library")

// importSpaceMargin is left free beyond what the files take: tag writes grow files a
// little, and a disk filled to the last byte breaks more than this import.
const importSpaceMargin = 64 << 20

// freeBytes reads a filesystem's free space. A var so a test can stand in a full disk.
var freeBytes = utilities.FreeBytes

// checkImportSpace refuses an import the library's filesystem cannot hold. A copy
// needs room for every file; a move only for the files on another filesystem, since a
// move within one is a rename. A download is always copied, so a seeding album needs
// its full size again — the case this exists for. A filesystem that cannot be asked
// is let through: refusing on a failed probe would block imports for a reason that
// has nothing to do with space.
func checkImportSpace(library models.Library, rows []ImportRow, mode modules.TransferMode) error {
	var need int64
	for _, row := range rows {
		if row.skipped() {
			continue
		}
		info, err := os.Stat(row.Source)
		if err != nil {
			continue // importRowReady reports a missing source
		}
		if mode == modules.TransferMove && utilities.SameFilesystem(row.Source, library.Path) {
			continue
		}
		need += info.Size()
	}
	if need == 0 {
		return nil
	}
	free, err := freeBytes(library.Path)
	if err != nil {
		logger.Log.Debugf("could not read the free space of %s: %s", library.Path, err.Error())
		return nil
	}
	if uint64(need)+importSpaceMargin > free {
		return fmt.Errorf("%w: these files take %s and %s has %s free — make room, or import fewer at a time",
			ErrImportNoSpace, formatBytes(uint64(need)), library.Name, formatBytes(free))
	}
	return nil
}

// formatBytes is a size for a sentence: 1.4 GB, 820 MB.
func formatBytes(n uint64) string {
	const unit = 1000
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := uint64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "kMGTPE"[exp])
}

func importTitle(plan ImportPlan) string {
	if plan.Auto {
		return fmt.Sprintf("Auto-import %s into %s", plan.Release.Title, plan.Library.Name)
	}
	return fmt.Sprintf("Import %s into %s", plan.Release.Title, plan.Library.Name)
}

func (r *Runner) importNow(plan ImportPlan, title string) {
	event := events.Begin(r.db, models.EventTypeFileImport, title)

	// Planned again, now. Anything at a target that was not there for the review is
	// not something the reviewer agreed to replace.
	approved := map[string]bool{}
	for _, row := range plan.Rows {
		for _, path := range row.Replaces {
			approved[path] = true
		}
	}
	review := r.ReviewImport(plan.Library, plan.Release, plan.ReleaseGroup, plan.Rows, plan.ReplaceEditions)
	rows := review.Rows
	// The editions being replaced, as they are now: a file of theirs the reviewer did not
	// see is not deleted, and the import does not start, since it would leave that file
	// mixed in with this edition.
	editionFiles := review.ReplacingFiles()
	reviewedEdition := map[string]bool{}
	for _, path := range plan.EditionFiles {
		reviewedEdition[path] = true
	}
	for _, path := range editionFiles {
		if !reviewedEdition[path] {
			if plan.Download != nil {
				r.setDownloadGroup(*plan.Download, models.DownloadGroupFailed)
			}
			msg := fmt.Sprintf("%s, of the edition being replaced, appeared since the import was reviewed — review the import again", path)
			events.Finish(r.db, event, models.EventStatusError, msg, map[string]any{"error": msg})
			return
		}
	}

	var todo []ImportRow
	for _, row := range rows {
		if !row.skipped() {
			todo = append(todo, row)
		}
	}
	// Again at the start of the job: the queue may have run something else first, and
	// a disk that filled up meanwhile would otherwise fail file by file, leaving half
	// an album in the library.
	if err := checkImportSpace(plan.Library, todo, plan.Mode); err != nil {
		if plan.Download != nil {
			// Offered again, like any failed album, once there is room.
			r.setDownloadGroup(*plan.Download, models.DownloadGroupFailed)
		}
		events.Finish(r.db, event, models.EventStatusError, err.Error(), map[string]any{"error": err.Error()})
		return
	}
	r.progTotal.Store(int64(len(todo)))
	r.setPhase(PhaseImporting)
	stopProgress := events.StartProgress(r.db, event, r.progressSnapshot)

	ctx := r.jobContext()
	libraries := map[uuid.UUID]models.Library{plan.Library.ID: plan.Library}
	refreshSet := modules.NewAlbumRefreshSet()
	var items []models.EventItem
	imported, replaced, tagFailures, stopped := 0, 0, 0, false
	var failed []string
	sourceDirs := map[string]bool{}
	targetDirs := map[string]bool{}

	for _, row := range todo {
		if ctx.Err() != nil {
			stopped = true
			break
		}
		r.setCurrent(filepath.Base(row.Source))
		item := models.EventItem{Path: row.Target, From: row.Source, Phase: models.EventItemPhaseImport}
		if row.Target == "" {
			item.Path = row.Source
		}

		fail := func(err error) {
			item.Status = models.EventItemStatusError
			item.Error = err.Error()
			failed = append(failed, row.Source)
			items = append(items, item)
			r.progDone.Add(1)
		}

		if err := importRowReady(row, approved); err != nil {
			fail(err)
			continue
		}
		if err := modules.TransferFile(row.Source, row.Target, plan.Mode); err != nil {
			fail(fmt.Errorf("could not %s the file into the library: %w", plan.Mode, err))
			continue
		}
		if plan.Mode == modules.TransferMove {
			sourceDirs[filepath.Dir(row.Source)] = true
		}
		targetDirs[filepath.Dir(row.Target)] = true
		replaced += r.removeReplaced(plan.Library, row)

		track, _ := modules.FindReleaseTrack(plan.Release, row.MBReleaseTrackID)
		indexed, err := r.recordImportedItem(plan.Library, plan.Release.ID, track, row.Target, plan.ReleaseGroup)
		if err != nil {
			fail(fmt.Errorf("imported to %s, but it could not be indexed: %w", row.Target, err))
			continue
		}
		imported++

		written, changes, err := r.retagItem(indexed, libraries, refreshSet)
		item.Status = models.EventItemStatusChanged
		item.TagsWritten = written
		item.Changes = changes
		if err != nil {
			// Imported and indexed either way: the file is where it belongs and its
			// identity is pinned, so the next Process tags it.
			item.Status = models.EventItemStatusError
			item.Error = "imported, but tags were not written: " + err.Error()
			tagFailures++
		}
		items = append(items, item)
		r.progDone.Add(1)
	}
	stopProgress()

	for dir := range sourceDirs {
		modules.RemoveEmptyDirs(dir, plan.Root)
	}

	// The replaced edition goes only once every file of this one is in place: a half-done
	// import must not cost the album it was replacing.
	var editionWarning string
	if len(editionFiles) > 0 {
		if len(failed) == 0 && !stopped {
			replaced += r.removeEdition(plan.Library, editionFiles, todo)
		} else {
			left := 0
			for _, path := range editionFiles {
				if !isImportTarget(path, todo) {
					left++
				}
			}
			if left > 0 {
				editionWarning = fmt.Sprintf("Not every file was imported, so the %d %s of the edition being replaced were kept — remove them, or import again", left, pluralFiles(left))
			}
		}
	}

	// The album is new to the collection's disk view; re-derive the artist it belongs
	// to, by the same authority the naming used for the artist folder.
	artistMBID := ""
	if credit := plan.Release.ReleaseGroup.ArtistCredit; len(credit) > 0 {
		artistMBID = credit[0].Artist.ID
	} else if len(plan.Release.ArtistCredit) > 0 {
		artistMBID = plan.Release.ArtistCredit[0].Artist.ID
	}
	var scanErr error
	var serverWarnings []string
	if imported > 0 {
		r.setPhase(PhaseCollection)
		_, scanErr = collection.RecordScanUnder(r.db, event, "Collection scan for "+plan.Release.Title, collection.RebuildScope{ArtistMBID: artistMBID}, nil)
		r.setPhase(PhasePlex)
		scanned := r.flushMediaServers(refreshSet, event)
		// Every imported file is at a path its media servers have not seen — a new
		// album, or new tracks of one they hold — and the refresh above reaches neither.
		// The tags are written by now, so the scan reads the finished files.
		serverWarnings = r.scanMediaServers(plan.Library, scanned)
		// "Not in Plex" is believed for an hour; the scan just made it stale, and the
		// album page would otherwise go without its link until then.
		for folder := range targetDirs {
			modules.ForgetPlexFolder(folder)
		}
	}

	status := models.EventStatusOK
	if len(failed) > 0 || tagFailures > 0 || scanErr != nil {
		status = models.EventStatusError
	}
	summary := fmt.Sprintf("%d of %d files imported into %s", imported, len(todo), plan.Library.Name)
	if replaced > 0 {
		summary += fmt.Sprintf(" · %d replaced", replaced)
	}
	if len(failed) > 0 {
		summary += fmt.Sprintf(" · %d failed", len(failed))
	}
	if tagFailures > 0 {
		summary += fmt.Sprintf(" · %d not tagged yet", tagFailures)
	}
	if stopped {
		summary = "stopped early — " + summary
	}
	event.Stats = []models.EventStat{
		{Label: "Files imported", Value: imported, Kind: models.EventStatNotable, Filter: models.EventItemStatusChanged},
		{Label: "Files replaced", Value: replaced},
		{Label: "Failed", Value: len(failed) + tagFailures, Kind: models.EventStatBad, Filter: models.EventItemStatusError},
	}
	details := map[string]any{
		"library":        plan.Library.Name,
		"release":        plan.Release.Title,
		"mb_release_id":  plan.Release.ID,
		"source":         plan.Root,
		"mode":           string(plan.Mode),
		"auto":           plan.Auto,
		"files_imported": imported,
		"files_replaced": replaced,
		"errors":         len(failed) + tagFailures,
	}
	if len(review.Replacing) > 0 {
		details["replaced_editions"] = review.Replacing
	}
	addWarnings(details, editionWarning)
	if scanErr != nil {
		addWarnings(details, "The files were imported, but the collection could not be updated: "+scanErr.Error())
	}
	// A media server that could not be asked to scan is a warning, not a failed import:
	// the files are in place, and the server's own scan finds them in time.
	for _, warning := range serverWarnings {
		addWarnings(details, "The files were imported, but "+warning+" — its own library scan will find them")
	}
	if plan.Download != nil {
		// An album that failed in part is offered again: what failed is still in the
		// download, and a second import plans around what the first one placed.
		groupState := models.DownloadGroupImported
		if imported == 0 || len(failed) > 0 || stopped {
			groupState = models.DownloadGroupFailed
		}
		r.setDownloadGroup(*plan.Download, groupState)
		var item models.DownloadItem
		if r.db.First(&item, "id = ?", plan.Download.ItemID).Error == nil {
			details["download"] = item.Name
			details["download_id"] = item.RemoteID
		}
	}
	if len(items) > r.detailRetention {
		items = items[:r.detailRetention]
	}
	events.Finish(r.db, event, status, summary, details)
	events.AddItems(r.db, event, items)
	events.Prune(r.db, r.eventRetention)
	logger.Log.Infof("file import finished. %s", summary)
}

// importRowReady re-checks a row the job is about to import against what was
// reviewed: it must still plan cleanly, and anything it would replace must have been
// in the plan the reviewer agreed to.
func importRowReady(row ImportRow, approved map[string]bool) error {
	if row.Error != "" {
		return errors.New(row.Error)
	}
	if row.Conflict == ImportConflictClash {
		return errors.New("goes to the same place as another file of this import")
	}
	if row.Conflict == ImportConflictOtherEdition {
		return errors.New(otherEditionMessage(row))
	}
	if row.Conflict == ImportConflictUnidentified {
		return errors.New(unidentifiedMessage(row))
	}
	for _, path := range row.Replaces {
		if !approved[path] {
			return fmt.Errorf("%s appeared since the import was reviewed — review the import again", path)
		}
	}
	if _, err := os.Stat(row.Source); err != nil {
		return fmt.Errorf("the source file is gone: %w", err)
	}
	return nil
}

// removeReplaced deletes what a row replaced, other than the file now at its target
// (the transfer already replaced that one in place), and the index rows of the files
// it deleted. It returns how many files the row replaced in all.
//
// It runs only after the new file is in place, so a failed transfer never costs the
// file it would have replaced. A folder the removal leaves empty is removed too, up to
// the library root — a copy of the track elsewhere is often the last file of its folder.
func (r *Runner) removeReplaced(library models.Library, row ImportRow) int {
	count := 0
	for _, path := range row.Replaces {
		count++
		if path == row.Target {
			continue
		}
		if err := r.deleteLibraryFile(library, path); err != nil {
			logger.Log.Warnf("import: could not remove %s, which %s replaced: %s", path, row.Target, err.Error())
			count--
		}
	}
	return count
}

// deleteLibraryFile removes a library file the import replaced, every row keyed by its
// path (index, tempo, fingerprint lookup), and the folders that leaves empty, up to —
// never including — the library root. A file already gone is not an error.
func (r *Runner) deleteLibraryFile(library models.Library, path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	r.db.Where("path = ?", path).Delete(&models.LibraryItem{})
	r.db.Where("path = ?", path).Delete(&models.TrackTempo{})
	r.db.Where("path = ?", path).Delete(&models.AcoustIDLookup{})
	modules.RemoveEmptyDirs(filepath.Dir(path), library.Path)
	return nil
}

// removeEdition deletes the files of an edition this import replaced, with every row
// keyed by their paths, and the folders that leaves empty up to the library root. A
// file this import wrote over is already replaced — its index row was re-used for the
// new file — and is only counted. It returns how many files were replaced.
func (r *Runner) removeEdition(library models.Library, files []string, imported []ImportRow) int {
	count := 0
	for _, path := range files {
		if isImportTarget(path, imported) {
			count++
			continue
		}
		if err := r.deleteLibraryFile(library, path); err != nil {
			logger.Log.Warnf("import: could not remove %s, of the edition it replaced: %s", path, err.Error())
			continue
		}
		count++
	}
	return count
}

// isImportTarget reports whether a path is where one of these rows put its file.
func isImportTarget(path string, rows []ImportRow) bool {
	for _, row := range rows {
		if row.Target == path {
			return true
		}
	}
	return false
}

// recordImportedItem writes the index row for an imported file: pinned to the track
// the reviewer chose, with the audio it was chosen for, exactly as a manual attach
// records one (routers.saveCorrelation). A row already at the path — the file this
// one replaced — is re-used, so it keeps its ID.
func (r *Runner) recordImportedItem(library models.Library, releaseID string, track modules.ReleaseTrack, path, releaseGroup string) (models.LibraryItem, error) {
	audioHash, err := components.PinAudioHash(path)
	if err != nil {
		logger.Log.Warnf("import: could not hash the audio of %s: %s", path, err.Error())
	}
	now := time.Now()

	var item models.LibraryItem
	err = r.db.Where("path = ?", path).First(&item).Error
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return item, err
	}
	item.LibraryID = library.ID
	item.Path = path
	item.MBReleaseID = releaseID
	item.MBReleaseTrackID = track.TrackID
	item.MBRecordingID = track.RecordingID
	item.CorrelationSource = models.CorrelationSourceManual
	item.CorrelatedByManager = models.ManagerTypeAutotaggerr
	item.CorrelatedAt = &now
	item.Pinned = true
	item.PinnedAudioHash = audioHash
	group := strings.TrimSpace(releaseGroup)
	item.ReleaseGroup = &group
	item.PinHeld = false
	item.Status = models.LibraryItemStatusOK
	item.Error = ""
	item.LastErrorAt = nil
	item.LastErrorTransient = false
	// Blank until the tag write stamps it, so a file whose write failed is processed
	// by the next run rather than skipped as unchanged.
	item.ProcessedVersion = ""
	item.TaggedWith = ""
	if info, statErr := os.Stat(path); statErr == nil {
		mod := info.ModTime()
		item.Size = info.Size()
		item.ModTime = &mod
	}
	if item.ID == uuid.Nil {
		err = r.db.Create(&item).Error
	} else {
		err = r.db.Save(&item).Error
	}
	return item, err
}

// ImportSourceFiles returns the sources of rows, in order and with repeats kept, so
// a caller validating them sees a file listed twice — two tracks claiming one file is
// a mapping error, not something to collapse.
func ImportSourceFiles(rows []ImportRow) []string {
	out := make([]string, len(rows))
	for i, row := range rows {
		out[i] = row.Source
	}
	return out
}
