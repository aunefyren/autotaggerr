package process

import (
	"path/filepath"
	"testing"

	"github.com/aunefyren/autotaggerr/components"
	"github.com/aunefyren/autotaggerr/models"
)

// conflictWorld is the import world with a profile that has conflict templates at both
// levels, and a second edition of its album (rel-2) cached.
func conflictWorld(t *testing.T) (importWorld, models.MusicBrainzReleaseResponse) {
	t.Helper()
	w := newImportWorld(t)
	if err := w.db.Model(&models.TaggerProfile{}).Where("id = ?", *w.library.TaggerProfileID).Updates(map[string]any{
		"naming_artist_folder_conflict": "{Artist Name} [{Artist MbId}]",
		"naming_album_folder_conflict":  "{Album Title} ({Release Year}) [{Edition MbId}]",
	}).Error; err != nil {
		t.Fatal(err)
	}
	other := w.release
	other.ID, other.Date, other.Country = "rel-2", "2011-01-01", "GB"
	other.Media = []models.MusicBrainzMedia{{Position: 1, Format: "CD", Tracks: []models.Track{
		{ID: "trk-2-1", Title: "Song One", Position: 1, Number: "1"},
		{ID: "trk-2-2", Title: "Song Two", Position: 2, Number: "2"},
	}}}
	seedReleaseCache(t, w.db, other)
	return w, other
}

func (w importWorld) index(t *testing.T, rel, releaseID, trackID string) {
	t.Helper()
	item := models.LibraryItem{LibraryID: w.library.ID, Path: filepath.Join(w.library.Path, filepath.FromSlash(rel)),
		MBReleaseID: releaseID, MBReleaseTrackID: trackID, Status: models.LibraryItemStatusOK}
	if err := w.db.Create(&item).Error; err != nil {
		t.Fatal(err)
	}
}

// The user's case: one edition is in the plain album folder and a second is imported.
// With an album conflict template the newcomer gets a folder of its own and no
// conflict, and the edition already there keeps its name. Replacing that edition
// instead frees the plain name for the import.
func TestImportUsesTheAlbumConflictTemplate(t *testing.T) {
	w, _ := conflictWorld(t)
	w.index(t, "Band/Album (2001)/02 Song Two.flac", "rel-2", "trk-2-2")

	rows := w.runner.ProposeImport(w.library, w.release, "", w.sources())
	for _, row := range rows {
		if row.Conflict != "" || row.Error != "" {
			t.Fatalf("row = %+v, want no conflict", row)
		}
		if dir := filepath.Dir(row.TargetRel); dir != "Band/Album (2001) [rel-1]" {
			t.Errorf("target = %s, want the conflict folder", row.TargetRel)
		}
	}

	if err := w.db.Create(&models.CollectionReleaseCopy{ReleaseMBID: "rel-2", LibraryID: w.library.ID, ReleaseGroupMBID: "rg-1", ArtistMBID: "art-1", Files: 1}).Error; err != nil {
		t.Fatal(err)
	}
	review := w.runner.ReviewImport(w.library, w.release, "", rows, []string{"rel-2"})
	if len(review.Replacing) != 1 {
		t.Fatalf("replacing = %v", review.Replacing)
	}
	for _, row := range review.Rows {
		if filepath.Dir(row.TargetRel) != "Band/Album (2001)" {
			t.Errorf("replacing the edition there, target = %s, want the plain folder", row.TargetRel)
		}
	}
}

// Another artist of the same name in the artist folder: the import's artist gets the
// conflict folder, and its album the plain album name inside it.
func TestImportUsesTheArtistConflictTemplate(t *testing.T) {
	w, _ := conflictWorld(t)
	namesake := importRelease()
	namesake.ID = "rel-9"
	namesake.Title, namesake.ReleaseGroup.ID, namesake.ReleaseGroup.Title = "Other", "rg-9", "Other"
	credit := []models.ArtistCredit{{Name: "Band", Artist: models.Artist{ID: "art-9", Name: "Band"}}}
	namesake.ArtistCredit, namesake.ReleaseGroup.ArtistCredit = credit, credit
	namesake.Media[0].Tracks = []models.Track{{ID: "trk-9-1", Title: "Theirs", Position: 1, Number: "1"}}
	seedReleaseCache(t, w.db, namesake)
	w.index(t, "Band/Other (2001)/01 Theirs.flac", "rel-9", "trk-9-1")

	for _, row := range w.runner.ProposeImport(w.library, w.release, "", w.sources()) {
		if row.Conflict != "" || filepath.Dir(row.TargetRel) != "Band [art-1]/Album (2001)" {
			t.Errorf("row = %+v, want the artist conflict folder", row)
		}
	}
}

// Organise keeps the incumbent: the edition whose files are in the plain folder stays,
// the other is named by the conflict template. With nobody in the plain folder, the
// album's edition with more files in the library takes it. When the incumbent is gone,
// moving the other back is proposed — for review, like every move.
func TestOrganiseKeepsTheIncumbentEdition(t *testing.T) {
	w, _ := conflictWorld(t)
	w.index(t, "Band/Album (2001)/01 Song One.flac", "rel-1", "trk-1")
	w.index(t, "Band/Album (2001)/02 Song Two.flac", "rel-1", "trk-2")
	w.index(t, "Band/Album (2001) [rel-2]/02 Song Two.flac", "rel-2", "trk-2-2")

	scope := OrganiseScope{LibraryID: w.library.ID}
	plan, err := w.runner.PlanOrganise(scope)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Moves) != 0 || plan.InPlace != 3 {
		t.Fatalf("plan = %+v, want everything in place", plan)
	}

	// The incumbent leaves: the other edition is proposed back to the plain name.
	w.db.Where("mb_release_id = ?", "rel-1").Delete(&models.LibraryItem{})
	plan, _ = w.runner.PlanOrganise(scope)
	if len(plan.Moves) != 1 || plan.Moves[0].ToRel != "Band/Album (2001)/02 Song Two.flac" {
		t.Errorf("after the incumbent left, plan = %+v", plan)
	}

	// Nobody in the plain folder: the edition with more files takes it, whichever is
	// read first — and the PATH row of either file says the same as the plan.
	w.db.Where("1 = 1").Delete(&models.LibraryItem{})
	w.index(t, "Band/elsewhere/a.flac", "rel-2", "trk-2-1")
	w.index(t, "Band/elsewhere/b.flac", "rel-2", "trk-2-2")
	w.index(t, "Band/random/c.flac", "rel-1", "trk-1")
	// The collection, as a rebuild after processing would leave it.
	for id, files := range map[string]int{"rel-1": 1, "rel-2": 2} {
		if err := w.db.Create(&models.CollectionReleaseCopy{ReleaseMBID: id, LibraryID: w.library.ID, ReleaseGroupMBID: "rg-1", ArtistMBID: "art-1", Files: files}).Error; err != nil {
			t.Fatal(err)
		}
	}
	plan, _ = w.runner.PlanOrganise(scope)
	want := map[string]string{
		"Band/elsewhere/a.flac": "Band/Album (2001)/01 Song One.flac",
		"Band/elsewhere/b.flac": "Band/Album (2001)/02 Song Two.flac",
		"Band/random/c.flac":    "Band/Album (2001) [rel-1]/01 Song One.flac",
	}
	if len(plan.Moves) != 3 {
		t.Fatalf("plan = %+v", plan)
	}
	for _, m := range plan.Moves {
		if want[m.FromRel] != m.ToRel || m.Conflict != "" {
			t.Errorf("%s → %s (%s), want %s", m.FromRel, m.ToRel, m.Conflict, want[m.FromRel])
		}
		var item models.LibraryItem
		w.db.First(&item, "id = ?", m.ItemID)
		diff, err := components.ComputeItemPath(w.db, w.runner.meta, item)
		if err != nil || diff.Desired != m.ToRel {
			t.Errorf("PATH row of %s = %+v, %v; the plan says %s", m.FromRel, diff, err, m.ToRel)
		}
	}
}
