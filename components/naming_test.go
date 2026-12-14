package components

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aunefyren/autotaggerr/models"
	"github.com/aunefyren/autotaggerr/modules"
	"gorm.io/gorm"
)

func namingRelease() models.MusicBrainzReleaseResponse {
	credit := []models.ArtistCredit{{Name: "Slint", Artist: models.Artist{ID: "a1", Name: "Slint"}}}
	return models.MusicBrainzReleaseResponse{
		ID: "rel-1", Title: "Spiderland", Date: "1991-03-27", ArtistCredit: credit,
		ReleaseGroup: models.ReleaseGroup{ID: "rg-1", Title: "Spiderland", FirstReleaseDate: "1991-03-27", ArtistCredit: credit},
		Media: []models.MusicBrainzMedia{{Position: 1, Format: "CD", Tracks: []models.Track{
			{ID: "t1", Position: 1, Title: "Breadcrumb Trail"},
		}}},
	}
}

// TestComputeItemPath: the PATH row is the library's profile naming rendered for the
// file's own correlation, relative to the library root — unchanged for a file already
// where its profile puts it, and marked as never acted on under Lidarr.
func TestComputeItemPath(t *testing.T) {
	db := testDB(t)
	meta := fakeMeta{release: func(string) (models.MusicBrainzReleaseResponse, error) { return namingRelease(), nil }}
	root := filepath.FromSlash("/music")

	profile := models.TaggerProfile{Name: "Lidarr-ish", WriteTags: true, NamingTrackFile: "{Artist Name} - {track:00} - {Track Title}"}
	if err := db.Create(&profile).Error; err != nil {
		t.Fatal(err)
	}
	lidarr := models.Manager{Name: "Lidarr", Type: models.ManagerTypeLidarr, Enabled: true}
	if err := db.Create(&lidarr).Error; err != nil {
		t.Fatal(err)
	}
	native := models.Library{Name: "Native", Path: root, Enabled: true, TaggerProfileID: &profile.ID}
	managed := models.Library{Name: "Managed", Path: filepath.FromSlash("/lidarr"), Enabled: true, TaggerProfileID: &profile.ID, ManagerID: &lidarr.ID}
	for _, l := range []*models.Library{&native, &managed} {
		if err := db.Create(l).Error; err != nil {
			t.Fatal(err)
		}
	}

	item := func(library models.Library, rel string) models.LibraryItem {
		return models.LibraryItem{LibraryID: library.ID, Path: filepath.Join(library.Path, filepath.FromSlash(rel)), MBReleaseID: "rel-1", MBReleaseTrackID: "t1"}
	}

	got, err := ComputeItemPath(db, meta, item(native, "Slint/Spiderland (1991)/Slint - 01 - Breadcrumb Trail.flac"))
	if err != nil {
		t.Fatal(err)
	}
	if got.Changed || got.Note != "" {
		t.Errorf("a file already in place should be unchanged: %+v", got)
	}

	got, err = ComputeItemPath(db, meta, item(native, "slint/spiderland/1 breadcrumb.flac"))
	if err != nil {
		t.Fatal(err)
	}
	if !got.Changed || got.Current != "slint/spiderland/1 breadcrumb.flac" || got.Desired != "Slint/Spiderland (1991)/Slint - 01 - Breadcrumb Trail.flac" {
		t.Errorf("misplaced file: %+v", got)
	}
	if got.Note != "" {
		t.Errorf("a native library's proposal carries no note: %q", got.Note)
	}

	got, err = ComputeItemPath(db, meta, item(managed, "slint/spiderland/1 breadcrumb.flac"))
	if err != nil {
		t.Fatal(err)
	}
	if !got.Changed || got.Note == "" {
		t.Errorf("under Lidarr the proposal must say it will not be acted on: %+v", got)
	}

	if _, err := ComputeItemPath(db, meta, models.LibraryItem{LibraryID: native.ID, Path: "/music/x.flac"}); err == nil {
		t.Error("an uncorrelated file has no proposed path")
	}
}

// A naming edit must not change the tagging fingerprint, or one template edit
// re-tags the whole library on the next run.
func TestNamingIsNotPartOfTheFingerprint(t *testing.T) {
	before := NewTagger(models.TaggerProfile{WriteTags: true}).Fingerprint()
	after := NewTagger(models.TaggerProfile{WriteTags: true, NamingAlbumFolder: "{Release Year} - {Album Title}"}).Fingerprint()
	if before != after {
		t.Error("changing a naming template changed the tagging fingerprint")
	}
}

// seedRelease puts a release in the MusicBrainz cache, which is where occupancy and the
// misplaced-file count read an indexed file's artist and release from.
func seedRelease(t *testing.T, db *gorm.DB, release models.MusicBrainzReleaseResponse) {
	t.Helper()
	modules.SetDB(db)
	t.Cleanup(func() { modules.SetDB(nil) })
	payload, _ := json.Marshal(release)
	if err := db.Create(&models.MusicbrainzReleaseCache{MBID: release.ID, Payload: string(payload),
		FetchedAt: time.Now(), ExpiresAt: time.Now().Add(time.Hour)}).Error; err != nil {
		t.Fatal(err)
	}
	if err := modules.MusicbrainzLoadCache(); err != nil {
		t.Fatal(err)
	}
}

// TestComputeItemPathConflict: with an album conflict template, a file whose plain
// album folder another release holds is proposed into the conflict folder, and the
// PATH row says why. The release in the folder keeps it.
func TestComputeItemPathConflict(t *testing.T) {
	db := testDB(t)
	mine := namingRelease()
	theirs := namingRelease()
	theirs.ID, theirs.Media[0].Tracks[0].ID = "rel-2", "t2"
	seedRelease(t, db, mine)
	seedRelease(t, db, theirs)
	meta := fakeMeta{release: func(id string) (models.MusicBrainzReleaseResponse, error) {
		if id == "rel-2" {
			return theirs, nil
		}
		return mine, nil
	}}
	profile := models.TaggerProfile{Name: "Editions", WriteTags: true, NamingAlbumFolderConflict: "{Album Title} ({Release Year}) [{Edition MbId}]"}
	if err := db.Create(&profile).Error; err != nil {
		t.Fatal(err)
	}
	library := models.Library{Name: "Native", Path: t.TempDir(), Enabled: true, TaggerProfileID: &profile.ID}
	if err := db.Create(&library).Error; err != nil {
		t.Fatal(err)
	}
	at := func(rel, releaseID, trackID string) models.LibraryItem {
		item := models.LibraryItem{LibraryID: library.ID, Path: filepath.Join(library.Path, filepath.FromSlash(rel)), MBReleaseID: releaseID, MBReleaseTrackID: trackID}
		if err := db.Create(&item).Error; err != nil {
			t.Fatal(err)
		}
		return item
	}
	there := at("Slint/Spiderland (1991)/01 Breadcrumb Trail.flac", "rel-2", "t2")
	elsewhere := at("slint/new/01.flac", "rel-1", "t1")

	got, err := ComputeItemPath(db, meta, elsewhere)
	if err != nil {
		t.Fatal(err)
	}
	if got.Desired != "Slint/Spiderland (1991) [rel-1]/01 Breadcrumb Trail.flac" || !strings.Contains(got.Conflict, `"Spiderland (1991)"`) {
		t.Errorf("newcomer: %+v", got)
	}
	got, _ = ComputeItemPath(db, meta, there)
	if got.Changed || got.Conflict != "" {
		t.Errorf("incumbent: %+v", got)
	}

	// The count an identity change reports: the newcomer is not where its naming puts
	// it, the incumbent is.
	if n := MisplacedFiles(db, []string{"rel-1", "rel-2"}); n != 1 {
		t.Errorf("MisplacedFiles = %d, want 1", n)
	}
}
