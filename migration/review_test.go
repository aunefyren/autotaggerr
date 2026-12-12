package migration

import (
	"strings"
	"testing"

	"github.com/aunefyren/autotaggerr/models"
	"github.com/aunefyren/autotaggerr/modules"
	"gorm.io/gorm"
)

// The review payload exists because the stored row reads as a row of zeroes for the
// commonest case on a manager-fed install. These cover the three questions it has to
// answer: what is wrong, do I own this, and what does approving do.

func ghostGroup(t *testing.T, db *gorm.DB, mbID, artistMBID, title string, mutate func(*models.CollectionReleaseGroup)) models.MusicbrainzMigration {
	t.Helper()
	storeGroup(t, db, mbID, artistMBID, title, mutate)
	m := models.MusicbrainzMigration{
		EntityType: models.MigrationEntityReleaseGroup,
		OldMBID:    mbID,
		Kind:       models.MigrationKindDeleted,
		Status:     models.MigrationStatusPending,
		Name:       title,
	}
	if err := db.Create(&m).Error; err != nil {
		t.Fatalf("create migration: %v", err)
	}
	return m
}

func ownFiles(t *testing.T, db *gorm.DB, releaseMBID, releaseGroupMBID, artistMBID string, n int) {
	t.Helper()
	if err := db.Create(&models.CollectionRelease{
		MBID: releaseMBID, ReleaseGroupMBID: releaseGroupMBID, ArtistMBID: artistMBID,
	}).Error; err != nil {
		t.Fatalf("create edition: %v", err)
	}
	for i := 0; i < n; i++ {
		if err := db.Create(&models.LibraryItem{
			Path:        releaseMBID + string(rune('a'+i)) + ".flac",
			Status:      models.LibraryItemStatusOK,
			MBReleaseID: releaseMBID,
		}).Error; err != nil {
			t.Fatalf("create item: %v", err)
		}
	}
}

// TestReviewCountsFilesUnderAnAlbum: "do I have files for this?" is the question a
// retirement most needs to answer, and the one the stored row cannot — AffectedFiles is
// zero for every release-group migration because files are keyed by release. Counting
// through the album's editions is the only route from one to the other.
func TestReviewCountsFilesUnderAnAlbum(t *testing.T) {
	db := testDB(t)
	m := ghostGroup(t, db, "rg-ghost", "artist-1", "Heatstroke", func(rg *models.CollectionReleaseGroup) {
		rg.Owned = true
	})
	if err := db.Create(&models.CollectionArtist{MBID: "artist-1", Name: "Some Band"}).Error; err != nil {
		t.Fatalf("create artist: %v", err)
	}
	ownFiles(t, db, "rel-a", "rg-ghost", "artist-1", 2)
	ownFiles(t, db, "rel-b", "rg-ghost", "artist-1", 1)

	r := NewReview(db, m)
	if r.FilesOnDisk != 3 {
		t.Errorf("FilesOnDisk = %d, want 3", r.FilesOnDisk)
	}
	if r.Editions != 2 {
		t.Errorf("Editions = %d, want 2", r.Editions)
	}
	if r.ArtistName != "Some Band" {
		t.Errorf("ArtistName = %q, want the artist a refresh would target", r.ArtistName)
	}
	if !strings.Contains(r.Problem, "3 files") {
		t.Errorf("the problem must say what is on disk, got %q", r.Problem)
	}
}

// TestReviewOfBlockedAlbumAsksTheManager: the case the user hits. An album the manager
// still lists is not refused — approving asks the manager — so the review has to say
// so before the press, and name the artist that will be refreshed.
func TestReviewOfBlockedAlbumAsksTheManager(t *testing.T) {
	db := testDB(t)
	seedLidarr(t, db)
	m := ghostGroup(t, db, "rg-ghost", "artist-1", "Heatstroke", func(rg *models.CollectionReleaseGroup) {
		rg.InCatalog = true
	})
	if err := db.Create(&models.CollectionArtist{MBID: "artist-1", Name: "Some Band"}).Error; err != nil {
		t.Fatalf("create artist: %v", err)
	}

	r := NewReview(db, m)
	if !r.NeedsManagerRefresh {
		t.Fatal("an album blocked only by the manager listing it must be repairable")
	}
	if r.Blocker == "" {
		t.Error("the blocker must be stated before approving, not after failing")
	}
	if !strings.Contains(r.Effect, "Some Band") {
		t.Errorf("the effect must name the artist the manager will re-read, got %q", r.Effect)
	}
	if r.FilesOnDisk != 0 || !strings.Contains(r.Problem, "no files") {
		t.Errorf("owning nothing must be said plainly, got %q", r.Problem)
	}
}

// TestReviewNamesTheRefreshSetting: with artist refresh turned off on every manager,
// the repair pass asks nobody, so "Ask the manager" used to queue a job that did
// nothing. The row is stuck instead, and its blocker names the setting holding it.
// One manager that may still be asked keeps the row repairable — the pass asks that one.
func TestReviewNamesTheRefreshSetting(t *testing.T) {
	db := testDB(t)
	m := ghostGroup(t, db, "rg-ghost", "artist-1", "Heatstroke", func(rg *models.CollectionReleaseGroup) {
		rg.InCatalog = true
	})
	off := models.Manager{
		Name: "Main Lidarr", Type: models.ManagerTypeLidarr, Enabled: true,
		LidarrBaseURL: "http://lidarr", LidarrAPIKey: "k", LidarrSkipArtistRefresh: true,
	}
	if err := db.Create(&off).Error; err != nil {
		t.Fatalf("create manager: %v", err)
	}

	r := NewReview(db, m)
	if r.NeedsManagerRefresh {
		t.Fatal("no manager can be asked, so approving must not offer to ask one")
	}
	if !strings.Contains(r.Blocker, `"Main Lidarr"`) || !strings.Contains(r.Blocker, "artist refresh is turned off") {
		t.Errorf("the blocker must name the setting and the manager, got %q", r.Blocker)
	}

	if err := db.Create(&models.Manager{
		Name: "Second Lidarr", Type: models.ManagerTypeLidarr, Enabled: true,
		LidarrBaseURL: "http://lidarr2", LidarrAPIKey: "k",
	}).Error; err != nil {
		t.Fatalf("create manager: %v", err)
	}
	if r := NewReview(db, m); !r.NeedsManagerRefresh {
		t.Error("a manager that may be asked keeps the row repairable")
	}
}

// TestReviewOfOwnedAlbumIsNotRepairable: files on disk are an objection a manager
// refresh cannot answer, so approving must not go and refresh anything. Getting this
// wrong would turn every owned ghost into a pointless write to the manager.
func TestReviewOfOwnedAlbumIsNotRepairable(t *testing.T) {
	db := testDB(t)
	m := ghostGroup(t, db, "rg-ghost", "artist-1", "Heatstroke", func(rg *models.CollectionReleaseGroup) {
		rg.Owned = true
		rg.InCatalog = true
	})

	r := NewReview(db, m)
	if r.NeedsManagerRefresh {
		t.Error("an owned album is blocked by the disk, which no refresh changes")
	}
	if !strings.Contains(r.Effect, "would not remove anything") {
		t.Errorf("the effect must say nothing will happen, got %q", r.Effect)
	}
}

// TestReviewOfRetirableAlbum: nothing claims it, so approving removes it — and must say
// that no file is touched, which is the fear the sentence exists to settle.
func TestReviewOfRetirableAlbum(t *testing.T) {
	db := testDB(t)
	m := ghostGroup(t, db, "rg-ghost", "artist-1", "Heatstroke", nil)

	r := NewReview(db, m)
	if r.Blocker != "" || r.NeedsManagerRefresh {
		t.Errorf("nothing claims this album, got blocker %q", r.Blocker)
	}
	if !strings.Contains(r.Effect, "No files are touched") {
		t.Errorf("the effect must rule out file changes, got %q", r.Effect)
	}
}

// TestReviewOfReleaseMerge: the merge case still has to explain itself, including the
// pin rule — a manual attachment following a merge is the least obvious behaviour here.
func TestReviewOfReleaseMerge(t *testing.T) {
	db := testDB(t)
	m := models.MusicbrainzMigration{
		EntityType:    models.MigrationEntityRelease,
		OldMBID:       "rel-old",
		NewMBID:       "rel-new",
		Kind:          models.MigrationKindRedirect,
		Status:        models.MigrationStatusPending,
		AffectedFiles: 4,
		TouchesPinned: true,
	}
	if err := db.Create(&m).Error; err != nil {
		t.Fatalf("create migration: %v", err)
	}

	r := NewReview(db, m)
	if !strings.Contains(r.Problem, "merged") {
		t.Errorf("a merge must be described as one, got %q", r.Problem)
	}
	if !strings.Contains(r.Effect, "4 files") {
		t.Errorf("the effect must state the impact, got %q", r.Effect)
	}
	if !strings.Contains(r.Effect, "manual attachment") {
		t.Errorf("the pin rule must be spelled out, got %q", r.Effect)
	}
}

// TestReviewOfRetiredAlbumDoesNotInventContext: an applied migration has no
// release-group row left to read. That is the state it wanted, not a failure, so the
// review renders with empty context rather than erroring or claiming a blocker.
func TestReviewOfRetiredAlbumDoesNotInventContext(t *testing.T) {
	db := testDB(t)
	m := models.MusicbrainzMigration{
		EntityType: models.MigrationEntityReleaseGroup,
		OldMBID:    "rg-gone",
		Kind:       models.MigrationKindDeleted,
		Status:     models.MigrationStatusApplied,
	}
	if err := db.Create(&m).Error; err != nil {
		t.Fatalf("create migration: %v", err)
	}

	r := NewReview(db, m)
	if r.Blocker != "" || r.NeedsManagerRefresh || r.FilesOnDisk != 0 {
		t.Errorf("a retired album has no context to report, got %+v", r)
	}
}

// One manager refresh settles every album of an artist's, so the queue has to say so
// before the press rather than leaving the user to approve seven more rows by hand.
func TestReviewCountsSiblingsWaitingOnTheSameArtist(t *testing.T) {
	db := testDB(t)
	first := ghostGroup(t, db, "rg-1", "art-1", "One", nil)
	ghostGroup(t, db, "rg-2", "art-1", "Two", nil)
	// A different artist's album is a different decision.
	ghostGroup(t, db, "rg-3", "art-2", "Three", nil)

	rows, _, err := List(db, ListOptions{Status: StatusOpen})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	reviews := Reviews(db, rows)

	byID := map[string]Review{}
	for _, r := range reviews {
		byID[r.OldMBID] = r
	}
	if byID["rg-1"].ArtistOpen != 2 {
		t.Errorf("artist_open for %s = %d, want 2", first.OldMBID, byID["rg-1"].ArtistOpen)
	}
	if byID["rg-3"].ArtistOpen != 1 {
		t.Errorf("artist_open for the other artist = %d, want 1", byID["rg-3"].ArtistOpen)
	}
}

// Nothing about a merged identity is particular to MusicBrainz, so the sentence names
// the source the row came from — including for rows written before there was a column
// to record it in.
func TestReviewNamesItsSource(t *testing.T) {
	db := testDB(t)
	m := ghostGroup(t, db, "rg-1", "art-1", "One", nil)

	r := NewReview(db, m)
	if r.Source != "MusicBrainz" {
		t.Errorf("source label = %q, want MusicBrainz for a row with no source recorded", r.Source)
	}
	if !strings.HasPrefix(r.Problem, "MusicBrainz ") {
		t.Errorf("problem = %q, want it to name the source that reported the change", r.Problem)
	}
}

// TestReviewPlacesTheTarget: a re-key's resolution says the album moved, and the row
// can now say where to — the album under its new ID, when the collection holds it.
func TestReviewPlacesTheTarget(t *testing.T) {
	db := testDB(t)
	storeGroup(t, db, "rg-new", "artist-1", "Heatstroke", nil)
	m := models.MusicbrainzMigration{
		EntityType: models.MigrationEntityReleaseGroup, OldMBID: "rg-old", NewMBID: "rg-new",
		Kind: models.MigrationKindRedirect, Status: models.MigrationStatusResolved,
	}
	if err := db.Create(&m).Error; err != nil {
		t.Fatal(err)
	}
	r := NewReview(db, m)
	if r.TargetArtistMBID != "artist-1" || r.TargetReleaseGroupMBID != "rg-new" {
		t.Errorf("target = %q/%q, want artist-1/rg-new", r.TargetArtistMBID, r.TargetReleaseGroupMBID)
	}

	m.NewMBID = "rg-elsewhere"
	if r := NewReview(db, m); r.TargetArtistMBID != "" || r.TargetReleaseGroupMBID != "" {
		t.Error("a target the collection does not hold must not be linked")
	}
}

// TestReviewOfADeletedReleaseNamesIt: a release deletion recorded with no name — every
// row from before deletions were named at detection — is named from its edition row,
// placed in its album, and counts the files on disk now rather than at detection.
func TestReviewOfADeletedReleaseNamesIt(t *testing.T) {
	db := testDB(t)
	storeGroup(t, db, "rg-1", "artist-1", "Heatstroke", nil)
	if err := db.Create(&models.CollectionArtist{MBID: "artist-1", Name: "Some Band"}).Error; err != nil {
		t.Fatalf("seed artist: %v", err)
	}
	ownFiles(t, db, "rel-gone", "rg-1", "artist-1", 2)
	if err := db.Model(&models.CollectionRelease{}).Where("mb_id = ?", "rel-gone").Update("title", "Heatstroke (Deluxe)").Error; err != nil {
		t.Fatalf("title edition: %v", err)
	}
	m := pendingDeletion(t, db, models.MigrationEntityRelease, "rel-gone")

	r := NewReview(db, m)
	if r.Name != "Heatstroke (Deluxe)" || r.AlbumTitle != "Heatstroke" || !r.AlbumInCollection || r.AlbumMBID != "rg-1" {
		t.Errorf("named %q of %q (%s, in collection %v), want the edition and its album", r.Name, r.AlbumTitle, r.AlbumMBID, r.AlbumInCollection)
	}
	if r.ArtistName != "Some Band" {
		t.Errorf("artist = %q, want Some Band", r.ArtistName)
	}
	if r.FilesOnDisk != 2 || !r.OwnedEdition {
		t.Errorf("files = %d, owned edition = %v; want the live count and the edition", r.FilesOnDisk, r.OwnedEdition)
	}
	for _, want := range []string{`"Heatstroke (Deluxe)" of "Heatstroke"`} {
		if !strings.Contains(r.Problem, want) {
			t.Errorf("problem = %q, want it to contain %q", r.Problem, want)
		}
	}
	for _, want := range []string{"2 files", "re-identification", "owned edition"} {
		if !strings.Contains(r.Effect, want) {
			t.Errorf("effect = %q, want it to contain %q", r.Effect, want)
		}
	}
}

// TestReviewOfADeletedReleaseFromTheCache: with no collection row left, the release's
// last cached payload still names it until the deletion is applied.
func TestReviewOfADeletedReleaseFromTheCache(t *testing.T) {
	db := testDB(t)
	modules.SeedMusicBrainzReleaseForTest(t, models.MusicBrainzReleaseResponse{
		ID:           "rel-cached",
		Title:        "Live at Somewhere",
		ArtistCredit: []models.ArtistCredit{{Name: "Some Band", Artist: models.Artist{ID: "artist-9"}}},
		ReleaseGroup: models.ReleaseGroup{ID: "rg-9", Title: "Live"},
	})
	r := NewReview(db, pendingDeletion(t, db, models.MigrationEntityRelease, "rel-cached"))
	if r.Name != "Live at Somewhere" || r.AlbumTitle != "Live" || r.ArtistName != "Some Band" || r.AlbumInCollection {
		t.Errorf("review = %q of %q by %q (in collection %v), want it named from the cache",
			r.Name, r.AlbumTitle, r.ArtistName, r.AlbumInCollection)
	}
}

// TestReviewOfADeletedReleaseWithNothingOnDisk: the effect used to promise to mark
// "0 files" and drop an edition that was not there. Each clause is now something
// approving actually does, and a want pinned to the edition is named as left alone.
func TestReviewOfADeletedReleaseWithNothingOnDisk(t *testing.T) {
	db := testDB(t)

	bare := NewReview(db, pendingDeletion(t, db, models.MigrationEntityRelease, "rel-bare"))
	if strings.Contains(bare.Effect, "0 files") || !strings.Contains(bare.Effect, "only closes the entry") {
		t.Errorf("effect with no references = %q", bare.Effect)
	}
	if !strings.Contains(bare.Problem, "was not recorded") {
		t.Errorf("problem for an unnamed edition = %q, want it to say the title is unknown", bare.Problem)
	}

	if err := db.Create(&models.CollectionDesire{ArtistMBID: "a", ReleaseGroupMBID: "rg", ReleaseMBID: "rel-wanted"}).Error; err != nil {
		t.Fatalf("seed want: %v", err)
	}
	wanted := NewReview(db, pendingDeletion(t, db, models.MigrationEntityRelease, "rel-wanted"))
	if wanted.Wants != 1 || strings.Contains(wanted.Effect, "0 files") ||
		!strings.Contains(wanted.Effect, "1 want names this edition") || !strings.Contains(wanted.Effect, "changes nothing on disk") {
		t.Errorf("effect with a pinned want = %q (wants %d)", wanted.Effect, wanted.Wants)
	}
}

// seedLidarr adds an enabled, configured Lidarr manager: the only kind of manager
// whose listing holds back an album retirement. Its address refuses connections, so
// a repair that asks it fails fast instead of reaching the network.
func seedLidarr(t *testing.T, db *gorm.DB) {
	t.Helper()
	if err := db.Create(&models.Manager{Name: "Lidarr", Type: models.ManagerTypeLidarr, Enabled: true,
		LidarrBaseURL: "http://127.0.0.1:1", LidarrAPIKey: "k"}).Error; err != nil {
		t.Fatalf("create Lidarr manager: %v", err)
	}
}

// TestReviewWithNoLidarrDoesNotAskTheManager: on an install with no Lidarr, "Ask the
// manager" queued a repair that only talks to Lidarr — it asked nobody and the row came
// back unchanged. The catalog flag is no objection there, so the row simply applies.
func TestReviewWithNoLidarrDoesNotAskTheManager(t *testing.T) {
	db := testDB(t)
	m := ghostGroup(t, db, "rg-ghost", "artist-1", "Tracks", func(rg *models.CollectionReleaseGroup) {
		rg.InCatalog = true
	})
	r := NewReview(db, m)
	if r.NeedsManagerRefresh || r.Blocker != "" {
		t.Errorf("needs refresh = %v, blocker = %q; want neither without a Lidarr", r.NeedsManagerRefresh, r.Blocker)
	}
	if !strings.Contains(r.Effect, "removes the album from your collection view") {
		t.Errorf("effect = %q, want the plain retirement", r.Effect)
	}
}

// TestReviewOfAWantedListedAlbumDoesNotAskTheManager: a want blocks a retirement and a
// manager refresh cannot clear it, so a listed album held by a want must not offer one.
func TestReviewOfAWantedListedAlbumDoesNotAskTheManager(t *testing.T) {
	db := testDB(t)
	m := ghostGroup(t, db, "rg-ghost", "artist-1", "Tracks", func(rg *models.CollectionReleaseGroup) {
		rg.InCatalog = true
	})
	if err := db.Create(&models.CollectionDesire{ArtistMBID: "artist-1", ReleaseGroupMBID: "rg-ghost"}).Error; err != nil {
		t.Fatalf("create want: %v", err)
	}
	r := NewReview(db, m)
	if r.NeedsManagerRefresh || r.Blocker == "" {
		t.Errorf("needs refresh = %v, blocker = %q; want the want's blocker, no refresh", r.NeedsManagerRefresh, r.Blocker)
	}
}
