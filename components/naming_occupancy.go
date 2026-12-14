package components

import (
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/aunefyren/autotaggerr/models"
	"github.com/aunefyren/autotaggerr/modules"
	"github.com/google/uuid"
	"golang.org/x/text/unicode/norm"
	"gorm.io/gorm"
)

// LibraryOccupancy is who holds the folders of one library, read from its index:
// modules.NamingOccupancy for rendering paths there with conflict templates. See
// docs/naming.md#conflict-templates.
//
// An artist folder is held by the artists its files' releases are named after
// (modules.NamingArtistID, the renderer's own authority), and an album folder by the
// releases of its files. Only identified files count: a file of unknown release can
// neither hold a folder nor be shared with — the import reports it as unidentified.
//
// When a folder is contested, the holder that keeps it is the incumbent: the identity
// with the most files in it, then the lowest MBID, so the answer never depends on the
// order anything was read in. Every other identity is told the folder is taken.
//
// An album folder nobody holds yet goes the same way among its claimants: the
// library's editions of the same album (release group) whose primary name renders
// there, counted by their files in the collection. That is a fact about the library,
// not about what a caller happens to be planning, so the item's PATH row, Organise at
// any scope and the import all give one answer. Two different albums whose names
// collide in an empty folder are not claimants of each other; whichever is placed
// first holds it, and Organise reports two arriving at once as a clash. An unheld
// artist folder has no claimants either: same-named artists are not findable by name
// without rendering the whole library, so it is first come, likewise.
//
// Folder names are compared case-folded and in NFC: on a case-insensitive filesystem
// two names differing only in case are one folder.
type LibraryOccupancy struct {
	db        *gorm.DB
	libraryID uuid.UUID
	root      string
	// leaving are releases whose files are about to go (an import replacing them), so
	// they hold nothing.
	leaving map[string]bool

	loadedAll bool
	loaded    map[string]bool // artist folder keys whose files were read
	artists   holders         // artist folder → artist MBID → files
	albums    holders         // artist folder + album folder → release MBID → files

	// naming renders the claimants of an unheld album folder.
	naming    models.NamingTemplates
	claimants map[string]map[string]int // album folder key → release MBID → files

	artistOf map[string]string // release MBID → its artist's MBID, "" for not known
}

type holders map[string]map[string]int

func (h holders) add(key, id string, n int) {
	if h[key] == nil {
		h[key] = map[string]int{}
	}
	h[key][id] += n
}

// NewLibraryOccupancy reads a library's folders lazily, an artist folder at a time, as
// the renderer asks about them. naming is the library's templates; leaving are releases
// whose files do not count.
func NewLibraryOccupancy(db *gorm.DB, library models.Library, naming models.NamingTemplates, leaving map[string]bool) *LibraryOccupancy {
	return &LibraryOccupancy{
		db: db, libraryID: library.ID, root: library.Path, leaving: leaving, naming: naming,
		loaded: map[string]bool{}, artists: holders{}, albums: holders{},
		claimants: map[string]map[string]int{}, artistOf: map[string]string{},
	}
}

// LoadAll reads every identified file of the library at once — for a caller that will
// ask about most of its folders, such as organising a whole library.
func (o *LibraryOccupancy) LoadAll() {
	if o.loadedAll {
		return
	}
	o.read("")
	o.loadedAll = true
}

func folderKey(name string) string { return strings.ToLower(norm.NFC.String(name)) }

func albumKey(artistFolder, albumFolder string) string {
	return folderKey(artistFolder) + "/" + folderKey(albumFolder)
}

// ensure reads the files of one artist folder, once.
func (o *LibraryOccupancy) ensure(artistFolder string) {
	key := folderKey(artistFolder)
	if o.loadedAll || o.loaded[key] {
		return
	}
	o.loaded[key] = true
	o.read(artistFolder)
}

// read adds the identified files below the root (artistFolder "") or below one artist
// folder. The prefix is compared lower-cased in SQL, which folds ASCII only, and again
// in Go, so a folder differing from its name in a non-ASCII case alone is missed —
// rarer than any collision this exists for.
func (o *LibraryOccupancy) read(artistFolder string) {
	prefix := o.root + string(filepath.Separator)
	if artistFolder != "" {
		prefix += artistFolder + string(filepath.Separator)
	}
	var rows []struct {
		Path        string
		MBReleaseID string `gorm:"column:mb_release_id"`
	}
	q := o.db.Model(&models.LibraryItem{}).Select("path", "mb_release_id").
		Where("library_id = ? AND mb_release_id <> ''", o.libraryID)
	if artistFolder != "" {
		q = q.Where("LOWER(SUBSTR(path, 1, ?)) = LOWER(?)", utf8.RuneCountInString(prefix), prefix)
	}
	q.Scan(&rows)
	for _, row := range rows {
		if o.leaving[row.MBReleaseID] {
			continue
		}
		rel, err := filepath.Rel(o.root, row.Path)
		if err != nil || strings.HasPrefix(rel, "..") {
			continue
		}
		segments := strings.Split(rel, string(filepath.Separator))
		if len(segments) < 2 {
			continue // a file at the root sits in no artist folder
		}
		if artistFolder != "" && folderKey(segments[0]) != folderKey(artistFolder) {
			continue
		}
		if artist := o.artistID(row.MBReleaseID); artist != "" {
			o.artists.add(folderKey(segments[0]), artist, 1)
		}
		if len(segments) >= 3 {
			o.albums.add(albumKey(segments[0], segments[1]), row.MBReleaseID, 1)
		}
	}
}

// artistID is the artist a release's folder is named after, from the release cache —
// every indexed release was fetched to be identified — or "" when it is not there.
func (o *LibraryOccupancy) artistID(releaseID string) string {
	if id, ok := o.artistOf[releaseID]; ok {
		return id
	}
	id := ""
	if release, ok := modules.CachedRelease(releaseID); ok {
		id = modules.NamingArtistID(release)
	}
	o.artistOf[releaseID] = id
	return id
}

// ArtistFolderTaken implements modules.NamingOccupancy.
func (o *LibraryOccupancy) ArtistFolderTaken(artistFolder, artistMBID string) bool {
	o.ensure(artistFolder)
	keeper := incumbent(o.artists[folderKey(artistFolder)])
	return keeper != "" && keeper != artistMBID
}

// AlbumFolderTaken implements modules.NamingOccupancy.
func (o *LibraryOccupancy) AlbumFolderTaken(artistFolder, albumFolder, releaseMBID string) bool {
	o.ensure(artistFolder)
	key := albumKey(artistFolder, albumFolder)
	set := o.albums[key]
	if len(set) == 0 {
		set = o.claimantsOf(key, releaseMBID)
	}
	keeper := incumbent(set)
	return keeper != "" && keeper != releaseMBID
}

// claimantsOf is who an unheld album folder belongs to: the library's editions of the
// asking release's album whose primary name renders into it, by their files. Read once
// per folder.
func (o *LibraryOccupancy) claimantsOf(key, releaseMBID string) map[string]int {
	if c, ok := o.claimants[key]; ok {
		return c
	}
	c := map[string]int{}
	o.claimants[key] = c
	group, ok := modules.CachedReleaseGroupID(releaseMBID)
	if !ok {
		return c
	}
	var copies []models.CollectionReleaseCopy
	o.db.Where("library_id = ? AND release_group_mb_id = ? AND files > 0", o.libraryID, group).Find(&copies)
	for _, cp := range copies {
		if o.leaving[cp.ReleaseMBID] {
			continue
		}
		release, ok := modules.CachedRelease(cp.ReleaseMBID)
		if !ok {
			continue
		}
		if path, ok := primaryFolders(o.naming, release); ok && albumKey(path.Artist, path.Album) == key {
			c[cp.ReleaseMBID] = cp.Files
		}
	}
	return c
}

// primaryFolders renders a release's artist and album folders with the primary
// templates, from its first track: the folder levels read nothing of the track or file.
func primaryFolders(naming models.NamingTemplates, release models.MusicBrainzReleaseResponse) (modules.LibraryPath, bool) {
	for _, media := range release.Media {
		for _, track := range media.Tracks {
			path, err := modules.RenderLibraryPath(naming, release, track.ID, modules.NamingFile{Ext: ".flac"})
			return path, err == nil
		}
	}
	return modules.LibraryPath{}, false
}

// incumbent is the identity with the most files, then the lowest MBID.
func incumbent(set map[string]int) string {
	ids := make([]string, 0, len(set))
	for id := range set {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	best, most := "", 0
	for _, id := range ids {
		if set[id] > most {
			best, most = id, set[id]
		}
	}
	return best
}

// MisplacedFiles counts the files of the given releases, in libraries Autotaggerr
// names (not Lidarr's), that are not where their library's naming puts them. It reads
// releases from the cache only and moves nothing: it is how an identity change says
// that Organise has work, since a new MBID in a template ({Edition MbId}) or a new
// name is a new path. See docs/naming.md#mbids-in-paths.
func MisplacedFiles(db *gorm.DB, releaseIDs []string) int {
	if db == nil || len(releaseIDs) == 0 {
		return 0
	}
	var items []models.LibraryItem
	db.Where("mb_release_id IN ? AND mb_release_track_id <> ''", releaseIDs).Find(&items)
	type lib struct {
		library models.Library
		naming  models.NamingTemplates
		occ     *LibraryOccupancy
		skip    bool
	}
	libs := map[uuid.UUID]*lib{}
	count := 0
	for _, item := range items {
		l, ok := libs[item.LibraryID]
		if !ok {
			l = &lib{}
			libs[item.LibraryID] = l
			if err := db.First(&l.library, "id = ?", item.LibraryID).Error; err != nil {
				l.skip = true
			} else if m, err := resolveManagerRow(db, l.library, true); err != nil || m.Type == models.ManagerTypeLidarr {
				l.skip = true
			} else {
				l.naming = TaggerForLibrary(db, l.library).Naming()
				l.occ = NewLibraryOccupancy(db, l.library, l.naming, nil)
			}
		}
		if l.skip {
			continue
		}
		release, ok := modules.CachedRelease(item.MBReleaseID)
		if !ok {
			continue
		}
		file := modules.NamingFileFor(item.Path, modules.NamingUsesAudio(l.naming), item.ReleaseGroup)
		path, err := modules.RenderLibraryPathIn(l.naming, release, item.MBReleaseTrackID, file, l.occ)
		if err != nil {
			continue
		}
		if norm.NFC.String(filepath.Join(l.library.Path, path.Rel())) != norm.NFC.String(item.Path) {
			count++
		}
	}
	return count
}

// MigratedReleases are the releases whose paths an identity change may have moved: the
// new ID of each release applied, and every release in the collection of each artist
// applied.
func MigratedReleases(db *gorm.DB, outcomes []MigrationOutcome) []string {
	seen := map[string]bool{}
	var out []string
	add := func(id string) {
		if id != "" && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	for _, o := range outcomes {
		if o.NewMBID == "" {
			continue
		}
		switch o.EntityType {
		case models.MigrationEntityRelease:
			add(o.NewMBID)
		case models.MigrationEntityArtist:
			var ids []string
			db.Model(&models.CollectionReleaseCopy{}).Where("artist_mb_id = ?", o.NewMBID).Distinct().Pluck("release_mb_id", &ids)
			for _, id := range ids {
				add(id)
			}
		}
	}
	return out
}

// MigrationOutcome is what MigratedReleases reads of an applied identity change.
type MigrationOutcome struct {
	EntityType, NewMBID string
}
