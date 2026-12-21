package collection

import (
	"sort"
	"time"

	"github.com/aunefyren/autotaggerr/models"
	"github.com/aunefyren/autotaggerr/modules"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// What a want can still lack. One want is one desire row — or, for a want derived from
// a follow or a manager's monitoring with no row behind it, the album as a whole.
//
// The decision is pure on purpose: it reads what is wanted and what is held and says
// what is outstanding, and nothing else. The collection views, the Wanted list and the
// MCP tools all read it, and a grabber that searches for what is missing must read the
// same answer rather than a second rule of its own.
const (
	// ShortfallKindAlbum: the album, any edition of it.
	ShortfallKindAlbum = "album"
	// ShortfallKindEdition: one particular edition, the whole of it.
	ShortfallKindEdition = "edition"
	// ShortfallKindSongs: particular songs, from an edition or from any.
	ShortfallKindSongs = "songs"

	// ShortfallMissing: nothing the want names is on disk.
	ShortfallMissing = "missing"
	// ShortfallPartial: some of it is on disk, not all of it.
	ShortfallPartial = "partial"
)

// EditionHolding is what is held of one edition in a view: every library, or one.
type EditionHolding struct {
	OwnedTracks int
	TotalTracks int
}

// fulfils reports whether this copy is the whole edition. A copy whose track count
// is unknown is taken as whole: a shortfall that cannot be sized is not reported,
// since "? of ? tracks" is not something a user can act on.
func (h EditionHolding) fulfils() bool {
	return h.TotalTracks == 0 || h.OwnedTracks >= h.TotalTracks
}

// Shortfall is one want and what it still lacks. A fulfilled want has none.
type Shortfall struct {
	Kind string `json:"kind"`
	// ReleaseMBID is the edition an edition or songs want names; empty for any.
	ReleaseMBID string `json:"release_mb_id"`
	State       string `json:"state"`
	// OwnedTracks / TotalTracks are the tracks of what the want names: the edition,
	// or for an album want its best-held edition. Total is 0 when not known.
	OwnedTracks int `json:"owned_tracks"`
	TotalTracks int `json:"total_tracks"`
	// WantedSongs / MissingRecordings: for a songs want, how many were asked for
	// and which of them are not on disk.
	WantedSongs       int      `json:"wanted_songs"`
	MissingRecordings []string `json:"missing_recordings"`
	// Source is who asked: "explicit", "auto" or "manager" — the same words as the
	// album view's wanted_source.
	Source string `json:"source"`
	// WantedSince is when the want was recorded; nil for a want with no row.
	WantedSince *time.Time `json:"wanted_since,omitempty"`
}

// OutstandingInput is everything Outstanding reads, for one album in one view.
type OutstandingInput struct {
	// Wanted is the view's verdict that the album is wanted at all; nothing is
	// outstanding of an album nobody wants.
	Wanted bool
	// DerivedSource is why it is wanted when no row says so (a follow, a manager's
	// monitoring): used for the album-wide want that stands in for the missing row.
	DerivedSource string
	// Desires are the album's wants in this view (already DesireInScope).
	Desires []models.CollectionDesire
	// Held is what the view holds of each edition of the album.
	Held map[string]EditionHolding
	// Recordings are the songs on disk in any held edition of the album. Only read
	// for songs wants, so it may be nil when there are none.
	Recordings map[string]bool
	// AlbumTracks is the album's track count when known, to size an album want of
	// which nothing is held.
	AlbumTracks int
}

// Outstanding lists what the album's wants still lack, one entry per unfulfilled
// want, worst first.
//
//   - An album want (any edition) is fulfilled by any whole held edition; with only
//     incomplete copies it is partial, sized by the best one; with none it is missing.
//   - An edition want is the same, for that edition only. Holding a different edition
//     does nothing for it — the case of wanting a second pressing of an album you own.
//   - A songs want is checked song by song against what is on disk in any edition:
//     a recording is the song, whichever pressing it came from.
//
// An album want next to edition wants for the same album is not listed: the editions
// narrow it, and listing both would report one missing album twice.
func Outstanding(in OutstandingInput) []Shortfall {
	if !in.Wanted {
		return []Shortfall{}
	}
	desires := in.Desires
	if len(desires) == 0 {
		desires = []models.CollectionDesire{{Source: in.DerivedSource}}
	}
	narrowed := false
	for _, d := range desires {
		if d.ReleaseMBID != "" && len(d.RecordingMBIDs) == 0 {
			narrowed = true
		}
	}

	out := []Shortfall{}
	for _, d := range desires {
		s := Shortfall{ReleaseMBID: d.ReleaseMBID, Source: shortfallSource(d.Source, in.DerivedSource)}
		if !d.CreatedAt.IsZero() {
			since := d.CreatedAt
			s.WantedSince = &since
		}
		switch {
		case len(d.RecordingMBIDs) > 0:
			s.Kind = ShortfallKindSongs
			if !songsShortfall(&s, d.RecordingMBIDs, in.Recordings) {
				continue
			}
		case d.ReleaseMBID != "":
			s.Kind = ShortfallKindEdition
			h, held := in.Held[d.ReleaseMBID]
			if held && h.fulfils() {
				continue
			}
			s.OwnedTracks, s.TotalTracks = h.OwnedTracks, h.TotalTracks
			s.State = ShortfallPartial
			if !held || h.OwnedTracks == 0 {
				s.State = ShortfallMissing
			}
		default:
			if narrowed {
				continue
			}
			s.Kind = ShortfallKindAlbum
			best, held := bestHolding(in.Held)
			if held && best.fulfils() {
				continue
			}
			s.OwnedTracks, s.TotalTracks = best.OwnedTracks, best.TotalTracks
			s.State = ShortfallPartial
			if !held || best.OwnedTracks == 0 {
				s.State = ShortfallMissing
				s.TotalTracks = in.AlbumTracks
			}
		}
		if s.MissingRecordings == nil {
			s.MissingRecordings = []string{}
		}
		out = append(out, s)
	}
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].State == ShortfallMissing && out[j].State != ShortfallMissing
	})
	return out
}

// WorstShortfall is the album's state in one word: missing if any want is wholly
// missing, else partial if any is short, else "".
func WorstShortfall(shortfalls []Shortfall) string {
	worst := ""
	for _, s := range shortfalls {
		if s.State == ShortfallMissing {
			return ShortfallMissing
		}
		worst = ShortfallPartial
	}
	return worst
}

// songsShortfall fills s for a songs want and reports whether anything is missing.
func songsShortfall(s *Shortfall, wanted []string, onDisk map[string]bool) bool {
	seen := map[string]bool{}
	for _, rec := range wanted {
		if rec == "" || seen[rec] {
			continue
		}
		seen[rec] = true
		s.WantedSongs++
		if !onDisk[rec] {
			s.MissingRecordings = append(s.MissingRecordings, rec)
		}
	}
	if len(s.MissingRecordings) == 0 {
		return false
	}
	s.OwnedTracks, s.TotalTracks = s.WantedSongs-len(s.MissingRecordings), s.WantedSongs
	s.State = ShortfallPartial
	if s.OwnedTracks == 0 {
		s.State = ShortfallMissing
	}
	return true
}

// bestHolding is the best-held edition: a whole one if any, else the most tracks.
func bestHolding(held map[string]EditionHolding) (EditionHolding, bool) {
	var best EditionHolding
	found := false
	for _, h := range held {
		switch {
		case !found:
			best, found = h, true
		case h.fulfils() && !best.fulfils():
			best = h
		case h.fulfils() == best.fulfils() && h.OwnedTracks > best.OwnedTracks:
			best = h
		}
	}
	return best, found
}

func shortfallSource(rowSource, derived string) string {
	switch rowSource {
	case models.DesireSourceAuto:
		return "auto"
	case models.DesireSourceManager:
		return "manager"
	case "":
		if derived != "" {
			return derived
		}
	}
	return "explicit"
}

// HeldEditions reports, per album, what the view holds of each of its editions:
// every library when library is uuid.Nil, else that library's copy. With
// releaseGroupMBIDs nil, every album; an empty non-nil slice, none.
func HeldEditions(db *gorm.DB, library uuid.UUID, releaseGroupMBIDs []string) (map[string]map[string]EditionHolding, error) {
	out := map[string]map[string]EditionHolding{}
	if releaseGroupMBIDs != nil && len(releaseGroupMBIDs) == 0 {
		return out, nil
	}
	var releases []models.CollectionRelease
	q := db.Model(&models.CollectionRelease{})
	if releaseGroupMBIDs != nil {
		q = q.Where("release_group_mb_id IN ?", releaseGroupMBIDs)
	}
	if err := q.Find(&releases).Error; err != nil {
		return nil, err
	}
	put := func(group, release string, h EditionHolding) {
		if out[group] == nil {
			out[group] = map[string]EditionHolding{}
		}
		out[group][release] = h
	}
	if library == uuid.Nil {
		for _, r := range releases {
			// A row with nothing held is no copy: the edition is known, not owned.
			if r.OwnedTracks == 0 {
				continue
			}
			put(r.ReleaseGroupMBID, r.MBID, EditionHolding{OwnedTracks: r.OwnedTracks, TotalTracks: r.TotalTracks})
		}
		return out, nil
	}
	totals := make(map[string]int, len(releases))
	for _, r := range releases {
		totals[r.MBID] = r.TotalTracks
	}
	var copies []models.CollectionReleaseCopy
	cq := db.Where("library_id = ?", library)
	if releaseGroupMBIDs != nil {
		cq = cq.Where("release_group_mb_id IN ?", releaseGroupMBIDs)
	}
	if err := cq.Find(&copies).Error; err != nil {
		return nil, err
	}
	for _, c := range copies {
		put(c.ReleaseGroupMBID, c.ReleaseMBID, EditionHolding{OwnedTracks: c.OwnedTracks, TotalTracks: totals[c.ReleaseMBID]})
	}
	return out, nil
}

// OwnedRecordings reports, per album, the songs on disk in any of its held editions:
// every library when library is uuid.Nil, else that one. Read only for albums with
// songs wants, so callers pass just those.
func OwnedRecordings(db *gorm.DB, library uuid.UUID, releaseGroupMBIDs []string) (map[string]map[string]bool, error) {
	out := map[string]map[string]bool{}
	if len(releaseGroupMBIDs) == 0 {
		return out, nil
	}
	var releases []models.CollectionRelease
	if err := db.Select("mb_id", "release_group_mb_id").
		Where("release_group_mb_id IN ?", releaseGroupMBIDs).Find(&releases).Error; err != nil {
		return nil, err
	}
	if len(releases) == 0 {
		return out, nil
	}
	groupOf := make(map[string]string, len(releases))
	ids := make([]string, 0, len(releases))
	for _, r := range releases {
		groupOf[r.MBID] = r.ReleaseGroupMBID
		ids = append(ids, r.MBID)
	}
	var rows []struct {
		MBReleaseID   string
		MBRecordingID string
	}
	q := db.Model(&models.LibraryItem{}).Select("mb_release_id", "mb_recording_id").
		Where("mb_release_id IN ? AND mb_recording_id <> ''", ids)
	if library != uuid.Nil {
		q = q.Where("library_id = ?", library)
	}
	if err := q.Distinct().Scan(&rows).Error; err != nil {
		return nil, err
	}
	for _, r := range rows {
		group := groupOf[r.MBReleaseID]
		if out[group] == nil {
			out[group] = map[string]bool{}
		}
		out[group][r.MBRecordingID] = true
	}
	return out, nil
}

// EditionLabel is what names an edition in a list: enough to tell it from the
// album's other editions without opening the album.
type EditionLabel struct {
	Title          string `json:"title"`
	Country        string `json:"country"`
	Date           string `json:"date"`
	Format         string `json:"format"`
	Disambiguation string `json:"disambiguation"`
	// TotalTracks is the edition's track count when known.
	TotalTracks int `json:"total_tracks"`
}

// EditionRef names an edition with the album it belongs to.
type EditionRef struct {
	ReleaseGroupMBID string
	ReleaseMBID      string
}

// EditionLabels names editions from what is already stored, never from MusicBrainz:
// the owned edition's row first, then the album's cached edition list, then the
// cached release itself. An edition none of them knows is absent.
func EditionLabels(db *gorm.DB, refs []EditionRef) (map[string]EditionLabel, error) {
	out := map[string]EditionLabel{}
	if len(refs) == 0 {
		return out, nil
	}
	ids := make([]string, 0, len(refs))
	for _, r := range refs {
		ids = append(ids, r.ReleaseMBID)
	}
	var owned []models.CollectionRelease
	if err := db.Where("mb_id IN ?", ids).Find(&owned).Error; err != nil {
		return nil, err
	}
	for _, r := range owned {
		out[r.MBID] = EditionLabel{Title: r.Title, Country: r.Country, Date: r.Date,
			Format: r.Format, Disambiguation: r.Disambiguation, TotalTracks: r.TotalTracks}
	}
	browsed := map[string]bool{}
	for _, ref := range refs {
		if _, ok := out[ref.ReleaseMBID]; ok || browsed[ref.ReleaseGroupMBID] {
			continue
		}
		browsed[ref.ReleaseGroupMBID] = true
		editions, _ := modules.CachedReleaseGroupReleases(ref.ReleaseGroupMBID)
		for _, e := range editions {
			if _, ok := out[e.ID]; ok {
				continue
			}
			label := EditionLabel{Title: e.Title, Country: e.Country, Date: e.Date, Disambiguation: e.Disambiguation}
			formats := make([]string, 0, len(e.Media))
			for _, m := range e.Media {
				formats = append(formats, m.Format)
				label.TotalTracks += m.TrackCount
			}
			label.Format = formatSummary(formats)
			out[e.ID] = label
		}
	}
	for _, ref := range refs {
		if _, ok := out[ref.ReleaseMBID]; ok {
			continue
		}
		if rel, ok := modules.CachedRelease(ref.ReleaseMBID); ok && rel.Title != "" {
			label := EditionLabel{Title: rel.Title, Country: rel.Country, Date: rel.Date,
				Disambiguation: rel.Disambiguation, Format: mediaSummary(rel)}
			for _, m := range rel.Media {
				label.TotalTracks += len(m.Tracks)
			}
			out[ref.ReleaseMBID] = label
		}
	}
	return out, nil
}
