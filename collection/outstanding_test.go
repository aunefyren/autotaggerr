package collection

import (
	"slices"
	"testing"

	"github.com/aunefyren/autotaggerr/models"
	"github.com/google/uuid"
)

func TestOutstanding(t *testing.T) {
	album := models.CollectionDesire{ReleaseGroupMBID: "rg"}
	edition := func(id string) models.CollectionDesire {
		return models.CollectionDesire{ReleaseGroupMBID: "rg", ReleaseMBID: id}
	}
	songs := func(release string, recs ...string) models.CollectionDesire {
		return models.CollectionDesire{ReleaseGroupMBID: "rg", ReleaseMBID: release, RecordingMBIDs: recs}
	}
	whole := EditionHolding{OwnedTracks: 12, TotalTracks: 12}
	short := EditionHolding{OwnedTracks: 9, TotalTracks: 12}

	type want struct{ kind, state, release string }
	cases := []struct {
		name string
		in   OutstandingInput
		want []want
	}{
		{"not wanted lacks nothing", OutstandingInput{Held: nil}, nil},
		{"any edition, none held", OutstandingInput{Wanted: true, Desires: []models.CollectionDesire{album}},
			[]want{{ShortfallKindAlbum, ShortfallMissing, ""}}},
		{"any edition, held short", OutstandingInput{Wanted: true, Desires: []models.CollectionDesire{album},
			Held: map[string]EditionHolding{"en": short}},
			[]want{{ShortfallKindAlbum, ShortfallPartial, ""}}},
		{"any edition, one whole of two", OutstandingInput{Wanted: true, Desires: []models.CollectionDesire{album},
			Held: map[string]EditionHolding{"en": short, "no": whole}}, nil},
		{"derived want with no rows", OutstandingInput{Wanted: true, DerivedSource: "auto"},
			[]want{{ShortfallKindAlbum, ShortfallMissing, ""}}},
		// The Tarzan case: owning the English edition does nothing for a want of the
		// Norwegian one.
		{"edition wanted, another held", OutstandingInput{Wanted: true, Desires: []models.CollectionDesire{edition("no")},
			Held: map[string]EditionHolding{"en": whole}},
			[]want{{ShortfallKindEdition, ShortfallMissing, "no"}}},
		{"edition wanted, held short", OutstandingInput{Wanted: true, Desires: []models.CollectionDesire{edition("no")},
			Held: map[string]EditionHolding{"no": short}},
			[]want{{ShortfallKindEdition, ShortfallPartial, "no"}}},
		{"edition wanted, held whole", OutstandingInput{Wanted: true, Desires: []models.CollectionDesire{edition("no")},
			Held: map[string]EditionHolding{"no": whole}}, nil},
		{"edition of unknown length counts as whole", OutstandingInput{Wanted: true,
			Desires: []models.CollectionDesire{edition("no")},
			Held:    map[string]EditionHolding{"no": {OwnedTracks: 3}}}, nil},
		{"album want narrowed by an edition want", OutstandingInput{Wanted: true,
			Desires: []models.CollectionDesire{album, edition("no")}},
			[]want{{ShortfallKindEdition, ShortfallMissing, "no"}}},
		{"songs, none on disk", OutstandingInput{Wanted: true, Desires: []models.CollectionDesire{songs("no", "r1", "r2")}},
			[]want{{ShortfallKindSongs, ShortfallMissing, "no"}}},
		{"songs, some on disk", OutstandingInput{Wanted: true, Desires: []models.CollectionDesire{songs("no", "r1", "r2")},
			Recordings: map[string]bool{"r1": true}},
			[]want{{ShortfallKindSongs, ShortfallPartial, "no"}}},
		// A recording is the song, whichever pressing it came from.
		{"songs, all on disk via another edition", OutstandingInput{Wanted: true,
			Desires: []models.CollectionDesire{songs("no", "r1", "r2")}, Recordings: map[string]bool{"r1": true, "r2": true}}, nil},
		{"songs do not narrow the album want", OutstandingInput{Wanted: true,
			Desires: []models.CollectionDesire{album, songs("no", "r1")}, Held: map[string]EditionHolding{"en": whole}},
			[]want{{ShortfallKindSongs, ShortfallMissing, "no"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Outstanding(tc.in)
			if len(got) != len(tc.want) {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
			for i, w := range tc.want {
				if got[i].Kind != w.kind || got[i].State != w.state || got[i].ReleaseMBID != w.release {
					t.Errorf("[%d] = %+v, want %+v", i, got[i], w)
				}
			}
		})
	}
}

func TestOutstandingSizesTheShortfall(t *testing.T) {
	got := Outstanding(OutstandingInput{Wanted: true, Desires: []models.CollectionDesire{
		{ReleaseGroupMBID: "rg", RecordingMBIDs: []string{"r1", "r2", "r3", "r2"}},
	}, Recordings: map[string]bool{"r2": true}})
	if len(got) != 1 {
		t.Fatalf("got %+v", got)
	}
	s := got[0]
	if s.WantedSongs != 3 || s.OwnedTracks != 1 || s.TotalTracks != 3 || !slices.Equal(s.MissingRecordings, []string{"r1", "r3"}) {
		t.Errorf("songs shortfall = %+v, want 1 of 3 on disk, r1 and r3 missing", s)
	}
	if s.Source != "explicit" {
		t.Errorf("source = %q, want explicit for a hand-authored row", s.Source)
	}

	got = Outstanding(OutstandingInput{Wanted: true, DerivedSource: "manager", AlbumTracks: 10})
	if got[0].TotalTracks != 10 || got[0].Source != "manager" || got[0].WantedSince != nil {
		t.Errorf("derived album = %+v, want sized by the album, manager, no date", got[0])
	}
}

func TestWorstShortfall(t *testing.T) {
	if got := WorstShortfall(nil); got != "" {
		t.Errorf("none = %q", got)
	}
	partial := Shortfall{State: ShortfallPartial}
	missing := Shortfall{State: ShortfallMissing}
	if got := WorstShortfall([]Shortfall{partial}); got != ShortfallPartial {
		t.Errorf("partial = %q", got)
	}
	if got := WorstShortfall([]Shortfall{partial, missing}); got != ShortfallMissing {
		t.Errorf("both = %q", got)
	}
}

func TestHeldEditionsAndOwnedRecordings(t *testing.T) {
	db := testDB(t)
	music, sandbox := uuid.New(), uuid.New()
	for _, row := range []any{
		&models.CollectionRelease{MBID: "rel-en", ReleaseGroupMBID: "rg", OwnedTracks: 12, TotalTracks: 12, Title: "Tarzan", Country: "GB"},
		&models.CollectionRelease{MBID: "rel-known", ReleaseGroupMBID: "rg", OwnedTracks: 0, TotalTracks: 14},
		&models.CollectionReleaseCopy{ReleaseMBID: "rel-en", LibraryID: music, ReleaseGroupMBID: "rg", OwnedTracks: 12},
		&models.CollectionReleaseCopy{ReleaseMBID: "rel-en", LibraryID: sandbox, ReleaseGroupMBID: "rg", OwnedTracks: 4},
		&models.LibraryItem{LibraryID: music, Path: "/m/1.flac", MBReleaseID: "rel-en", MBRecordingID: "r1"},
		&models.LibraryItem{LibraryID: sandbox, Path: "/s/2.flac", MBReleaseID: "rel-en", MBRecordingID: "r2"},
		&models.LibraryItem{LibraryID: music, Path: "/m/3.flac", MBReleaseID: "rel-other"},
	} {
		if err := db.Create(row).Error; err != nil {
			t.Fatalf("seed %T: %v", row, err)
		}
	}

	all, err := HeldEditions(db, uuid.Nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(all["rg"]) != 1 || all["rg"]["rel-en"] != (EditionHolding{12, 12}) {
		t.Errorf("overview held = %+v, want only the edition with tracks", all["rg"])
	}
	in, err := HeldEditions(db, sandbox, []string{"rg"})
	if err != nil {
		t.Fatal(err)
	}
	if in["rg"]["rel-en"] != (EditionHolding{4, 12}) {
		t.Errorf("sandbox held = %+v, want its copy sized by the edition", in["rg"])
	}
	if none, _ := HeldEditions(db, uuid.Nil, []string{}); len(none) != 0 {
		t.Errorf("no albums named = %+v", none)
	}

	recs, err := OwnedRecordings(db, uuid.Nil, []string{"rg"})
	if err != nil {
		t.Fatal(err)
	}
	if !recs["rg"]["r1"] || !recs["rg"]["r2"] || len(recs["rg"]) != 2 {
		t.Errorf("recordings = %+v", recs)
	}
	recs, _ = OwnedRecordings(db, music, []string{"rg"})
	if !recs["rg"]["r1"] || recs["rg"]["r2"] {
		t.Errorf("music recordings = %+v, want r1 only", recs)
	}

	labels, err := EditionLabels(db, []EditionRef{{"rg", "rel-en"}, {"rg", "rel-unknown"}})
	if err != nil {
		t.Fatal(err)
	}
	if labels["rel-en"].Title != "Tarzan" || labels["rel-en"].Country != "GB" {
		t.Errorf("label = %+v", labels["rel-en"])
	}
	if _, ok := labels["rel-unknown"]; ok {
		t.Errorf("an edition nothing stores was named: %+v", labels["rel-unknown"])
	}
}
