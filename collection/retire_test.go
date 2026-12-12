package collection

import (
	"strings"
	"testing"
	"time"

	"github.com/aunefyren/autotaggerr/models"
	"gorm.io/gorm"
)

// RetireReleaseGroup is prune's rules minus the guard the evidence overrules — another
// credited artist.
// These tests pin exactly which guards survived, because the difference between the
// two paths is the whole reason there are two.

// TestRetireRemovesRepairedAwayGroup: the case all of this exists for — an album the
// manager has stopped listing (a refresh dropped it), nobody owns, nobody asked for,
// and whose ID resolves nowhere.
func TestRetireRemovesRepairedAwayGroup(t *testing.T) {
	db := testDB(t)
	storeGroup(t, db, "rg-ghost", "artist-1", nil)

	removed, reason, err := RetireReleaseGroup(db, "rg-ghost")
	if err != nil {
		t.Fatalf("retire: %v", err)
	}
	if !removed {
		t.Fatalf("want the group retired, refused with: %s", reason)
	}
	if groupExists(t, db, "rg-ghost") {
		t.Error("the release-group row is still there")
	}

	var links int64
	if err := db.Model(&models.CollectionReleaseGroupArtist{}).
		Where("release_group_mb_id = ?", "rg-ghost").Count(&links).Error; err != nil {
		t.Fatalf("count links: %v", err)
	}
	if links != 0 {
		t.Errorf("credit links left behind: %d", links)
	}
}

// TestRetireRefusesGroupStillInCatalog: deleting a row the manager still lists is
// futile — SyncManagers upserts a row per manager album, so the next sync restores it.
// The refusal has to name the fix, because the user's next move is in the manager.
func TestRetireRefusesGroupStillInCatalog(t *testing.T) {
	db := testDB(t)
	seedLidarr(t, db)
	storeGroup(t, db, "rg-listed", "artist-1", func(rg *models.CollectionReleaseGroup) {
		rg.InCatalog = true
	})

	removed, reason, err := RetireReleaseGroup(db, "rg-listed")
	if err != nil {
		t.Fatalf("retire: %v", err)
	}
	if removed {
		t.Fatal("must not retire a row the manager will restore on the next sync")
	}
	if !strings.Contains(reason, "refresh the artist") {
		t.Errorf("the refusal must name the fix, got %q", reason)
	}
	if !groupExists(t, db, "rg-listed") {
		t.Error("the row was deleted despite the refusal")
	}
}

// TestRetireRefusesOwnedGroup: files on disk outrank a MusicBrainz 404. The ID being
// unreadable does not make the audio stop existing, and removing the row would drop
// the album off the artist page while its files sit in the library.
func TestRetireRefusesOwnedGroup(t *testing.T) {
	db := testDB(t)
	storeGroup(t, db, "rg-owned", "artist-1", func(rg *models.CollectionReleaseGroup) {
		rg.Owned = true
	})

	removed, reason, err := RetireReleaseGroup(db, "rg-owned")
	if err != nil {
		t.Fatalf("retire: %v", err)
	}
	if removed {
		t.Fatal("must not retire a group with files on disk")
	}
	if reason == "" {
		t.Error("a refusal must say why")
	}
	if !groupExists(t, db, "rg-owned") {
		t.Error("the row was deleted despite the refusal")
	}
}

// TestRetireRefusesWantedGroup: authored intent is never collateral damage — the rule
// the deletion path already follows everywhere else.
func TestRetireRefusesWantedGroup(t *testing.T) {
	db := testDB(t)
	storeGroup(t, db, "rg-wanted", "artist-1", nil)
	if err := db.Create(&models.CollectionDesire{
		ArtistMBID: "artist-1", ReleaseGroupMBID: "rg-wanted",
	}).Error; err != nil {
		t.Fatalf("create desire: %v", err)
	}

	removed, reason, err := RetireReleaseGroup(db, "rg-wanted")
	if err != nil {
		t.Fatalf("retire: %v", err)
	}
	if removed {
		t.Fatal("must not retire a group somebody asked for")
	}
	if reason == "" {
		t.Error("a refusal must say why")
	}
}

// TestRetireRemovesCoCreditedGroup: a 404 is about the ID, not one artist's claim, so
// another credit points at the same dead ID and protects nothing. Refusing here left a
// dead collaboration permanently blocked — prune deferred to the co-credit too.
func TestRetireRemovesCoCreditedGroup(t *testing.T) {
	db := testDB(t)
	storeGroup(t, db, "rg-collab", "artist-1", nil)
	if err := db.Create(&models.CollectionReleaseGroupArtist{
		ReleaseGroupMBID: "rg-collab", ArtistMBID: "artist-2", Position: 1,
	}).Error; err != nil {
		t.Fatalf("create second credit: %v", err)
	}

	removed, reason, err := RetireReleaseGroup(db, "rg-collab")
	if err != nil {
		t.Fatalf("retire: %v", err)
	}
	if !removed {
		t.Fatalf("want the co-credited group retired, refused with: %s", reason)
	}
	var links int64
	if err := db.Model(&models.CollectionReleaseGroupArtist{}).
		Where("release_group_mb_id = ?", "rg-collab").Count(&links).Error; err != nil {
		t.Fatalf("count links: %v", err)
	}
	if links != 0 {
		t.Errorf("%d credit links left behind; every artist's must go", links)
	}
}

// TestRetireRefusalNamesTheClaim: the reason is shown on a held migration, so it has
// to say which claim to clear rather than list every possibility.
func TestRetireRefusalNamesTheClaim(t *testing.T) {
	cases := map[string]struct {
		claim func(t *testing.T, db *gorm.DB)
		want  string
	}{
		"want": {
			claim: func(t *testing.T, db *gorm.DB) {
				if err := db.Create(&models.CollectionDesire{
					ArtistMBID: "artist-1", ReleaseGroupMBID: "rg-held",
				}).Error; err != nil {
					t.Fatalf("create desire: %v", err)
				}
			},
			want: "wanted",
		},
		"edition": {
			claim: func(t *testing.T, db *gorm.DB) {
				if err := db.Create(&models.CollectionRelease{
					MBID: "rel-1", ReleaseGroupMBID: "rg-held",
				}).Error; err != nil {
					t.Fatalf("create release: %v", err)
				}
			},
			want: "edition",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			db := testDB(t)
			storeGroup(t, db, "rg-held", "artist-1", nil)
			tc.claim(t, db)

			removed, reason, err := RetireReleaseGroup(db, "rg-held")
			if err != nil {
				t.Fatalf("retire: %v", err)
			}
			if removed {
				t.Fatal("must not retire a claimed group")
			}
			if !strings.Contains(reason, tc.want) {
				t.Errorf("reason = %q, want it to name the %s", reason, tc.want)
			}
		})
	}
}

// TestRetireMissingGroupIsNotAnError: retiring a row that is already gone is the state
// the caller wanted. Approving the same migration twice, or an artist prune having
// taken the row first, must not surface as a failure.
func TestRetireMissingGroupIsNotAnError(t *testing.T) {
	db := testDB(t)

	removed, reason, err := RetireReleaseGroup(db, "rg-absent")
	if err != nil {
		t.Fatalf("retire: %v", err)
	}
	if removed {
		t.Error("nothing was there to remove")
	}
	if reason != "" {
		t.Errorf("an absent row is not a refusal, got %q", reason)
	}
}

// TestGhostReleaseGroupsListsCatalogOnly: the Lidarr-sync finding counts albums the
// manager still lists. A recorded deletion for a group no manager claims is not the
// manager's problem to fix and would be noise on that pass.
func TestGhostReleaseGroupsListsCatalogOnly(t *testing.T) {
	db := testDB(t)
	storeGroup(t, db, "rg-in-catalog", "artist-1", func(rg *models.CollectionReleaseGroup) {
		rg.InCatalog = true
	})
	storeGroup(t, db, "rg-not-in-catalog", "artist-1", nil)
	storeGroup(t, db, "rg-healthy", "artist-1", func(rg *models.CollectionReleaseGroup) {
		rg.InCatalog = true
	})

	for _, id := range []string{"rg-in-catalog", "rg-not-in-catalog"} {
		if err := db.Create(&models.MusicbrainzMigration{
			EntityType: models.MigrationEntityReleaseGroup,
			OldMBID:    id,
			Kind:       models.MigrationKindDeleted,
			Status:     models.MigrationStatusPending,
			DetectedAt: time.Now(),
		}).Error; err != nil {
			t.Fatalf("create migration: %v", err)
		}
	}

	ghosts, err := GhostReleaseGroups(db)
	if err != nil {
		t.Fatalf("ghosts: %v", err)
	}
	if len(ghosts) != 1 || ghosts[0] != "rg-in-catalog" {
		t.Fatalf("ghosts = %v, want [rg-in-catalog]", ghosts)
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

// TestRetireIgnoresACatalogNoLidarrCanRestore: `in_catalog` holds a retirement back
// only because a Lidarr sync would put the row straight back. With no Lidarr that can
// sync — a native-only install, or one whose Lidarr was removed, disabled or never
// configured — the flag is MusicBrainz's own discography or a leftover, and the 404
// is final.
func TestRetireIgnoresACatalogNoLidarrCanRestore(t *testing.T) {
	cases := []struct {
		name    string
		manager *models.Manager
	}{
		{"no Lidarr at all", nil},
		{"a disabled Lidarr", &models.Manager{Name: "Old", Type: models.ManagerTypeLidarr, Enabled: false, LidarrBaseURL: "http://127.0.0.1:1", LidarrAPIKey: "k"}},
		{"an unconfigured Lidarr", &models.Manager{Name: "Blank", Type: models.ManagerTypeLidarr, Enabled: true}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			db := testDB(t)
			if c.manager != nil {
				if err := db.Create(c.manager).Error; err != nil {
					t.Fatalf("create manager: %v", err)
				}
				// GORM skips a false bool on create; write it explicitly.
				if err := db.Model(c.manager).Update("enabled", c.manager.Enabled).Error; err != nil {
					t.Fatalf("set enabled: %v", err)
				}
			}
			storeGroup(t, db, "rg-listed", "artist-1", func(rg *models.CollectionReleaseGroup) {
				rg.InCatalog = true
			})
			if ok, reason, err := ReleaseGroupRetirable(db, "rg-listed"); !ok || reason != "" || err != nil {
				t.Fatalf("retirable = %v, %q, %v; want retirable", ok, reason, err)
			}
			removed, reason, err := RetireReleaseGroup(db, "rg-listed")
			if !removed || reason != "" || err != nil {
				t.Errorf("retire = %v, %q, %v; want removed", removed, reason, err)
			}
		})
	}
}
