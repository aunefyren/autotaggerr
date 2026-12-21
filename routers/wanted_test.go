package routers

import (
	"testing"

	"github.com/aunefyren/autotaggerr/collection"
	"github.com/aunefyren/autotaggerr/models"
)

// TestWantedEditionOfAnOwnedAlbum: owning one edition of an album does nothing for a
// want of another, so the artist counts it missing, the album says which edition, and
// the Wanted list carries it — the three readings of one answer.
func TestWantedEditionOfAnOwnedAlbum(t *testing.T) {
	r, api := setupAPI(t)
	token := loginToken(t, r)

	music := models.Library{Name: "Music", Path: "/music", Enabled: true}
	for _, row := range []any{&music,
		&models.CollectionArtist{MBID: "art-1", Name: "Phil Collins", ManagedBy: models.ManagedByAutotaggerr},
		&models.CollectionReleaseGroup{MBID: "rg-tarzan", ArtistMBID: "art-1", Title: "Tarzan", PrimaryType: "Album",
			Owned: true, OwnedTracks: 12, TotalTracks: 12},
		&models.CollectionRelease{MBID: "rel-en", ReleaseGroupMBID: "rg-tarzan", ArtistMBID: "art-1",
			Title: "Tarzan", Country: "GB", OwnedTracks: 12, TotalTracks: 12},
		&models.CollectionReleaseGroup{MBID: "rg-songs", ArtistMBID: "art-1", Title: "Hits", PrimaryType: "Album",
			Owned: true, OwnedTracks: 1, TotalTracks: 16},
		&models.CollectionRelease{MBID: "rel-hits", ReleaseGroupMBID: "rg-songs", ArtistMBID: "art-1",
			Title: "Hits", OwnedTracks: 1, TotalTracks: 16},
		&models.LibraryItem{Path: "/music/hits/01.flac", MBReleaseID: "rel-hits", MBRecordingID: "rec-1"},
		&models.CollectionDesire{ArtistMBID: "art-1", ReleaseGroupMBID: "rg-tarzan", ReleaseMBID: "rel-no"},
		&models.CollectionDesire{ArtistMBID: "art-1", ReleaseGroupMBID: "rg-songs", ReleaseMBID: "rel-hits",
			RecordingMBIDs: []string{"rec-1", "rec-2"}},
	} {
		if item, ok := row.(*models.LibraryItem); ok {
			item.LibraryID = music.ID
		}
		if err := api.DB.Create(row).Error; err != nil {
			t.Fatalf("seed %T: %v", row, err)
		}
	}

	type artistRow struct {
		Missing       int `json:"missing_count"`
		PartialWanted int `json:"partial_wanted_count"`
		Unowned       int `json:"unowned_wanted_count"`
	}
	artists := decodeJSON[[]artistRow](t, r, "GET", "/api/v1/artists", token, nil)
	if len(artists) != 1 || artists[0].Missing != 1 || artists[0].PartialWanted != 1 || artists[0].Unowned != 0 {
		t.Errorf("artists = %+v, want Tarzan missing and Hits partly on disk, and no album without files", artists)
	}

	type wanted struct {
		Kind              string                   `json:"kind"`
		State             string                   `json:"state"`
		ReleaseMBID       string                   `json:"release_mb_id"`
		Title             string                   `json:"title"`
		ArtistName        string                   `json:"artist_name"`
		OwnedTracks       int                      `json:"owned_tracks"`
		TotalTracks       int                      `json:"total_tracks"`
		MissingRecordings []string                 `json:"missing_recordings"`
		Edition           *collection.EditionLabel `json:"edition"`
	}
	rows := decodeJSON[[]wanted](t, r, "GET", "/api/v1/wanted", token, nil)
	if len(rows) != 2 {
		t.Fatalf("wanted = %+v, want two rows", rows)
	}
	tarzan, hits := rows[0], rows[1]
	if tarzan.Title != "Tarzan" || tarzan.Kind != collection.ShortfallKindEdition ||
		tarzan.State != collection.ShortfallMissing || tarzan.ReleaseMBID != "rel-no" || tarzan.ArtistName != "Phil Collins" {
		t.Errorf("first row = %+v, want Tarzan's Norwegian edition missing, listed first", tarzan)
	}
	if hits.Kind != collection.ShortfallKindSongs || hits.State != collection.ShortfallPartial ||
		hits.OwnedTracks != 1 || hits.TotalTracks != 2 || len(hits.MissingRecordings) != 1 || hits.MissingRecordings[0] != "rec-2" {
		t.Errorf("second row = %+v, want 1 of 2 songs with rec-2 missing", hits)
	}
	if hits.Edition == nil || hits.Edition.Title != "Hits" {
		t.Errorf("songs edition = %+v, want it named from the owned edition", hits.Edition)
	}

	type album struct {
		MBID      string                 `json:"mb_id"`
		Shortfall string                 `json:"shortfall"`
		Outstand  []collection.Shortfall `json:"outstanding"`
	}
	detail := decodeJSON[struct {
		ReleaseGroups []album `json:"release_groups"`
	}](t, r, "GET", "/api/v1/artists/art-1", token, nil)
	for _, g := range detail.ReleaseGroups {
		if g.MBID == "rg-tarzan" && (g.Shortfall != collection.ShortfallMissing || len(g.Outstand) != 1) {
			t.Errorf("artist page Tarzan = %+v, want the edition missing", g)
		}
	}

	in := decodeJSON[[]wanted](t, r, "GET", "/api/v1/wanted?library="+music.ID.String(), token, nil)
	if len(in) != 2 {
		t.Errorf("wanted in Music = %+v, want the same two rows", in)
	}
}
