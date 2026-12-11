package process

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aunefyren/autotaggerr/models"
	"github.com/aunefyren/autotaggerr/modules"
)

// seedOtherEdition caches a second edition of the import world's album — rel-2, of
// release-group group — and puts its files in the library under folder, indexed: the
// two tracks the import also has, and a bonus track it does not.
func seedOtherEdition(t *testing.T, w importWorld, group, folder string) []string {
	t.Helper()
	other := w.release
	other.ID, other.Date, other.Country, other.Disambiguation = "rel-2", "2011-01-01", "GB", "remaster"
	other.ReleaseGroup.ID = group
	other.Media = []models.MusicBrainzMedia{{Position: 1, Format: "CD", Tracks: []models.Track{
		{ID: "trk-2-1", Title: "Song One", Position: 1, Number: "1"},
		{ID: "trk-2-2", Title: "Song Two", Position: 2, Number: "2"},
		{ID: "trk-2-3", Title: "Bonus", Position: 3, Number: "3"},
	}}}
	seedReleaseCache(t, w.db, other)

	var paths []string
	for i, name := range []string{"01 Song One.flac", "02 Song Two.flac", "03 Bonus.flac"} {
		path := filepath.Join(w.library.Path, filepath.FromSlash(folder), name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("old edition"), 0o644); err != nil {
			t.Fatal(err)
		}
		item := models.LibraryItem{LibraryID: w.library.ID, Path: path, MBReleaseID: "rel-2", MBReleaseTrackID: other.Media[0].Tracks[i].ID, Status: models.LibraryItemStatusOK}
		if err := w.db.Create(&item).Error; err != nil {
			t.Fatal(err)
		}
		paths = append(paths, path)
	}
	return paths
}

func (w importWorld) reviewedPlan(review ImportReview, mode modules.TransferMode) ImportPlan {
	return ImportPlan{Library: w.library, Release: w.release, Root: w.root, Mode: mode, Rows: review.Rows,
		ReplaceEditions: review.Replacing, EditionFiles: review.ReplacingFiles()}
}

// One edition per album, the usual library: a second edition of an album whose folder
// does not tell editions apart is refused as it stands, but offered for replacement —
// and replacing it puts the new edition in and takes every file of the old one away,
// the tracks the new one lacks included.
func TestImportReplacesTheEditionInItsFolder(t *testing.T) {
	w := newImportWorld(t)
	old := seedOtherEdition(t, w, "rg-1", "Band/Album (2001)")

	review := w.runner.ReviewImport(w.library, w.release, "", w.runner.ProposeImport(w.library, w.release, "", w.sources()), nil)
	if len(review.Editions) != 1 || review.Editions[0].MBReleaseID != "rel-2" || !review.Editions[0].SharesFolder ||
		len(review.Editions[0].Files) != 3 || review.Editions[0].Folders[0] != "Band/Album (2001)" {
		t.Fatalf("editions = %+v, want rel-2 in this import's folder with three files", review.Editions)
	}
	if review.Editions[0].Label != "Album (2011, GB, remaster)" {
		t.Errorf("label = %q", review.Editions[0].Label)
	}
	if err := CheckImportPlan(review.Rows); err == nil || !strings.Contains(err.Error(), "replace that edition") {
		t.Errorf("without a decision, CheckImportPlan = %v, want an other_edition refusal", err)
	}

	review = w.runner.ReviewImport(w.library, w.release, "", review.Rows, []string{"rel-2"})
	if len(review.Replacing) != 1 {
		t.Fatalf("replacing = %v", review.Replacing)
	}
	for _, row := range review.Rows {
		// The file at each target is the old edition's: the edition's consent covers it.
		if row.Conflict != "" || len(row.Replaces) != 0 {
			t.Errorf("replacing the edition, row = %+v, want no conflict", row)
		}
	}
	if err := CheckImportPlan(review.Rows); err != nil {
		t.Fatalf("CheckImportPlan = %v", err)
	}

	if err := w.runner.Import(w.reviewedPlan(review, modules.TransferCopy)); err != nil {
		t.Fatalf("Import: %v", err)
	}
	w.runner.waitIdle(t)

	if _, err := os.Stat(old[2]); !os.IsNotExist(err) {
		t.Error("the old edition's bonus track should be removed")
	}
	for _, row := range review.Rows {
		if data, err := os.ReadFile(row.Target); err != nil || string(data) == "old edition" {
			t.Errorf("%s should hold the imported file", row.Target)
		}
	}
	var left int64
	w.db.Model(&models.LibraryItem{}).Where("mb_release_id = ?", "rel-2").Count(&left)
	if left != 0 {
		t.Errorf("%d index rows of the old edition left", left)
	}
	var now int64
	w.db.Model(&models.LibraryItem{}).Where("mb_release_id = ?", "rel-1").Count(&now)
	if now != 2 {
		t.Errorf("%d index rows of the new edition, want 2", now)
	}
	var event models.Event
	if err := w.db.Where("type = ?", models.EventTypeFileImport).First(&event).Error; err != nil {
		t.Fatal(err)
	}
	if event.Status != models.EventStatusOK || !strings.Contains(event.Summary, "3 replaced") {
		t.Errorf("event = %s %q, want ok with 3 replaced", event.Status, event.Summary)
	}
}

// A file of the old edition that appeared after the review is not deleted unseen, and
// the import does not start: it would be left mixed in with the new edition.
func TestImportEditionReplacementRefusesUnreviewedFiles(t *testing.T) {
	w := newImportWorld(t)
	seedOtherEdition(t, w, "rg-1", "Band/Album (2001)")
	review := w.runner.ReviewImport(w.library, w.release, "", w.runner.ProposeImport(w.library, w.release, "", w.sources()), []string{"rel-2"})
	plan := w.reviewedPlan(review, modules.TransferCopy)
	plan.EditionFiles = plan.EditionFiles[:2]

	if err := w.runner.Import(plan); err != nil {
		t.Fatalf("Import: %v", err)
	}
	w.runner.waitIdle(t)

	var event models.Event
	if err := w.db.Where("type = ?", models.EventTypeFileImport).First(&event).Error; err != nil {
		t.Fatal(err)
	}
	if event.Status != models.EventStatusError || !strings.Contains(event.Summary, "review the import again") {
		t.Errorf("event = %s %q, want a refusal", event.Status, event.Summary)
	}
	if data, _ := os.ReadFile(review.Rows[0].Target); string(data) != "old edition" {
		t.Error("nothing should have been imported")
	}
}

// An import that does not finish keeps what is left of the edition it was replacing,
// and says so.
func TestImportEditionReplacementKeepsTheOldEditionWhenAFileFails(t *testing.T) {
	w := newImportWorld(t)
	old := seedOtherEdition(t, w, "rg-1", "Band/Album (2001)")
	review := w.runner.ReviewImport(w.library, w.release, "", w.runner.ProposeImport(w.library, w.release, "", w.sources()), []string{"rel-2"})
	plan := w.reviewedPlan(review, modules.TransferCopy)
	if err := os.Remove(w.sources()[1]); err != nil {
		t.Fatal(err)
	}

	w.runner.importNow(plan, "Import Album into Music")

	if _, err := os.Stat(old[2]); err != nil {
		t.Error("the old edition's bonus track should be kept when the import failed in part")
	}
	var event models.Event
	if err := w.db.Where("type = ?", models.EventTypeFileImport).First(&event).Error; err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(fmt.Sprint(event.Details[models.EventDetailWarnings]), "were kept") {
		t.Errorf("details = %s, want a warning that the old edition was kept", event.Details)
	}
}

// With an album folder that tells editions apart both can be kept, which stays what
// an import does unless asked; asked, the other edition's folder goes with it.
func TestImportReplacesAnEditionInAnotherFolder(t *testing.T) {
	w := newImportWorld(t)
	profile := models.TaggerProfile{Name: "Editions", WriteTags: true, NamingAlbumFolder: "{Album Title} ({Release Year}) [{Edition Year}]"}
	if err := w.db.Create(&profile).Error; err != nil {
		t.Fatal(err)
	}
	w.library.TaggerProfileID = &profile.ID
	if err := w.db.Save(&w.library).Error; err != nil {
		t.Fatal(err)
	}
	old := seedOtherEdition(t, w, "rg-1", "Band/Album (2001) [2011]")
	// Editions in another folder are known from the collection.
	copyRow := models.CollectionReleaseCopy{ReleaseMBID: "rel-2", LibraryID: w.library.ID, ReleaseGroupMBID: "rg-1", OwnedTracks: 3, Files: 3}
	if err := w.db.Create(&copyRow).Error; err != nil {
		t.Fatal(err)
	}

	review := w.runner.ReviewImport(w.library, w.release, "", w.runner.ProposeImport(w.library, w.release, "", w.sources()), nil)
	if len(review.Editions) != 1 || review.Editions[0].SharesFolder {
		t.Fatalf("editions = %+v, want rel-2 in a folder of its own", review.Editions)
	}
	if err := CheckImportPlan(review.Rows); err != nil {
		t.Fatalf("keeping both should plan cleanly: %v", err)
	}

	review = w.runner.ReviewImport(w.library, w.release, "", review.Rows, []string{"rel-2"})
	if err := w.runner.Import(w.reviewedPlan(review, modules.TransferCopy)); err != nil {
		t.Fatalf("Import: %v", err)
	}
	w.runner.waitIdle(t)
	if _, err := os.Stat(filepath.Dir(old[0])); !os.IsNotExist(err) {
		t.Error("the replaced edition's emptied folder should be removed")
	}
	if _, err := os.Stat(review.Rows[0].Target); err != nil {
		t.Errorf("the new edition should be in place: %v", err)
	}
}

// A different album that happens to render the same folder is not this album's
// edition: it is never offered for replacement, and naming it does not clear the way.
func TestImportNeverReplacesAnotherAlbum(t *testing.T) {
	w := newImportWorld(t)
	seedOtherEdition(t, w, "rg-other", "Band/Album (2001)")

	review := w.runner.ReviewImport(w.library, w.release, "", w.runner.ProposeImport(w.library, w.release, "", w.sources()), []string{"rel-2"})
	if len(review.Editions) != 0 || len(review.Replacing) != 0 {
		t.Errorf("editions = %+v replacing = %v, want nothing offered", review.Editions, review.Replacing)
	}
	for _, row := range review.Rows {
		if row.Conflict != ImportConflictOtherEdition {
			t.Errorf("row = %+v, want other_edition", row)
		}
	}
}
