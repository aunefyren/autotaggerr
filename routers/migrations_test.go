package routers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aunefyren/autotaggerr/models"
)

func seedMigration(t *testing.T, api *API, entity, old, new, status string) models.MusicbrainzMigration {
	t.Helper()
	m := models.MusicbrainzMigration{
		EntityType: entity,
		OldMBID:    old,
		NewMBID:    new,
		Kind:       models.MigrationKindRedirect,
		Status:     status,
	}
	if err := api.DB.Create(&m).Error; err != nil {
		t.Fatalf("create migration: %v", err)
	}
	return m
}

func TestListMigrationsFiltersByStatus(t *testing.T) {
	r, api := setupAPI(t)
	token := loginToken(t, r)

	seedMigration(t, api, models.MigrationEntityRelease, "rel-old", "rel-new", models.MigrationStatusPending)
	seedMigration(t, api, models.MigrationEntityArtist, "art-old", "art-new", models.MigrationStatusApplied)

	w := do(r, "GET", "/api/v1/migrations", token, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("code = %d, body %s", w.Code, w.Body.String())
	}
	var all struct {
		Migrations []models.MusicbrainzMigration `json:"migrations"`
		Pending    int                           `json:"pending"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &all); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(all.Migrations) != 2 {
		t.Errorf("migrations = %d, want 2", len(all.Migrations))
	}
	if all.Pending != 1 {
		t.Errorf("pending count = %d, want 1", all.Pending)
	}

	w = do(r, "GET", "/api/v1/migrations?status=pending", token, nil)
	if err := json.Unmarshal(w.Body.Bytes(), &all); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(all.Migrations) != 1 || all.Migrations[0].OldMBID != "rel-old" {
		t.Errorf("filtered = %+v, want just the pending one", all.Migrations)
	}
}

func TestApproveMigrationAppliesIt(t *testing.T) {
	r, api := setupAPI(t)
	token := loginToken(t, r)

	root := t.TempDir()
	lib := models.Library{Name: "L", Path: root, Enabled: true}
	if err := api.DB.Create(&lib).Error; err != nil {
		t.Fatalf("create library: %v", err)
	}
	// Rebuild (run after approval) now proves each row still exists before
	// aggregating it, so the fixture needs a real file — a path that was never
	// written is indistinguishable from one that has since been deleted.
	itemPath := filepath.Join(root, "a.flac")
	if err := os.WriteFile(itemPath, []byte("x"), 0o644); err != nil {
		t.Fatalf("seed file: %v", err)
	}
	if err := api.DB.Create(&models.LibraryItem{
		LibraryID: lib.ID, Path: itemPath, Status: models.LibraryItemStatusOK, MBReleaseID: "rel-old",
	}).Error; err != nil {
		t.Fatalf("create item: %v", err)
	}
	m := seedMigration(t, api, models.MigrationEntityRelease, "rel-old", "rel-new", models.MigrationStatusPending)

	w := do(r, "POST", "/api/v1/migrations/"+m.ID.String()+"/approve", token, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("code = %d, body %s", w.Code, w.Body.String())
	}

	var item models.LibraryItem
	if err := api.DB.First(&item).Error; err != nil {
		t.Fatalf("find item: %v", err)
	}
	if item.MBReleaseID != "rel-new" {
		t.Errorf("item release = %q, want rel-new", item.MBReleaseID)
	}

	// Approving twice is a conflict, not a silent second application.
	w = do(r, "POST", "/api/v1/migrations/"+m.ID.String()+"/approve", token, nil)
	if w.Code != http.StatusBadRequest {
		t.Errorf("re-approve code = %d, want 400", w.Code)
	}
}

func TestDismissMigration(t *testing.T) {
	r, api := setupAPI(t)
	token := loginToken(t, r)
	m := seedMigration(t, api, models.MigrationEntityRelease, "rel-old", "rel-new", models.MigrationStatusPending)

	w := do(r, "POST", "/api/v1/migrations/"+m.ID.String()+"/dismiss", token, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("code = %d, body %s", w.Code, w.Body.String())
	}

	var row models.MusicbrainzMigration
	if err := api.DB.First(&row, "id = ?", m.ID).Error; err != nil {
		t.Fatalf("find: %v", err)
	}
	if row.Status != models.MigrationStatusDismissed {
		t.Errorf("status = %q, want dismissed", row.Status)
	}
}

func TestMigrationsRequireAuth(t *testing.T) {
	r, _ := setupAPI(t)
	for _, path := range []string{"/api/v1/migrations", "/api/v1/migrations/policy"} {
		if w := do(r, "GET", path, "", nil); w.Code != http.StatusUnauthorized {
			t.Errorf("%s unauthenticated code = %d, want 401", path, w.Code)
		}
	}
}

// The sweep is hours of rate-limited work, so the endpoint must hand back control
// immediately rather than holding the request open until it finishes.
func TestVerifyIdentitiesReturnsImmediately(t *testing.T) {
	r, _ := setupAPI(t)
	token := loginToken(t, r)

	w := do(r, "POST", "/api/v1/migrations/verify", token, nil)
	if w.Code != http.StatusAccepted {
		t.Fatalf("code = %d, want 202; body %s", w.Code, w.Body.String())
	}
}

func TestVerifyIdentitiesRequiresAuth(t *testing.T) {
	r, _ := setupAPI(t)
	if w := do(r, "POST", "/api/v1/migrations/verify", "", nil); w.Code != http.StatusUnauthorized {
		t.Errorf("code = %d, want 401", w.Code)
	}
}

func TestMigrationPolicyEndpoint(t *testing.T) {
	r, _ := setupAPI(t)
	token := loginToken(t, r)

	w := do(r, "GET", "/api/v1/migrations/policy", token, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("code = %d, body %s", w.Code, w.Body.String())
	}
	var policy map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &policy); err != nil {
		t.Fatalf("decode: %v", err)
	}
	for _, key := range []string{"review_releases", "review_artists", "review_pinned", "review_deletions"} {
		if _, ok := policy[key]; !ok {
			t.Errorf("policy response missing %q", key)
		}
	}
}

// TestApproveBlockedAlbumAsksTheManager: the case a live Lidarr install runs into.
//
// A release-group whose ID no longer resolves but which the manager still lists cannot
// simply be retired — the next sync would put it straight back. Approving used to
// return the reason as a 400 and tell the user to go and press refresh in Lidarr
// themselves, which is the one step Autotaggerr can do for them. It now queues that
// refresh and answers 202, because the manager's command is waited on for minutes.
func TestApproveBlockedAlbumAsksTheManager(t *testing.T) {
	r, api := setupAPI(t)
	token := loginToken(t, r)
	if err := api.DB.Create(&models.Manager{Name: "Lidarr", Type: models.ManagerTypeLidarr, Enabled: true,
		LidarrBaseURL: "http://127.0.0.1:1", LidarrAPIKey: "k"}).Error; err != nil {
		t.Fatalf("create Lidarr manager: %v", err)
	}
	// The approve queues the repair job, which writes events and drains migrations in
	// the background. Left running, it outlives the test and races TempDir's cleanup
	// (CI: "directory not empty"). Registered after setupAPI so it runs first. Not in
	// setupAPI itself: other tests queue jobs that would wait on musicbrainz.org.
	t.Cleanup(api.Scan.Wait)

	if err := api.DB.Create(&models.CollectionArtist{MBID: "artist-1", Name: "Some Band"}).Error; err != nil {
		t.Fatalf("create artist: %v", err)
	}
	if err := api.DB.Create(&models.CollectionReleaseGroup{
		MBID: "rg-ghost", ArtistMBID: "artist-1", Title: "Heatstroke", InCatalog: true,
	}).Error; err != nil {
		t.Fatalf("create release-group: %v", err)
	}
	m := models.MusicbrainzMigration{
		EntityType: models.MigrationEntityReleaseGroup,
		OldMBID:    "rg-ghost",
		Kind:       models.MigrationKindDeleted,
		Status:     models.MigrationStatusPending,
		Name:       "Heatstroke",
	}
	if err := api.DB.Create(&m).Error; err != nil {
		t.Fatalf("create migration: %v", err)
	}

	w := do(r, "POST", "/api/v1/migrations/"+m.ID.String()+"/approve", token, nil)
	if w.Code != http.StatusAccepted {
		t.Fatalf("code = %d, want 202; body %s", w.Code, w.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body["artist_mbid"] != "artist-1" {
		t.Errorf("artist_mbid = %v, want the artist to be refreshed", body["artist_mbid"])
	}

	// The row is left alone: nothing has been decided yet, and marking it applied or
	// failed here would report an outcome the manager has not given.
	var row models.MusicbrainzMigration
	if err := api.DB.First(&row, "id = ?", m.ID).Error; err != nil {
		t.Fatalf("find: %v", err)
	}
	if row.Status != models.MigrationStatusPending {
		t.Errorf("status = %q, want it still pending until the manager answers", row.Status)
	}
	// But it does not look untouched. A press that answers 202 and changes nothing on
	// screen is indistinguishable from a broken button, so the row carries the fact that
	// a refresh is in flight — durably, so a reload still shows it.
	if row.RepairQueuedAt == nil {
		t.Error("the row does not show that a manager refresh is running for it")
	}
	if body["queued"] != true {
		t.Errorf("queued = %v, want the client to be able to tell this from an application", body["queued"])
	}
}

// TestListMigrationsExplainsItself: a review queue of bare IDs and zeroes is not a
// review queue. Every pending row must arrive with what is wrong and what approving
// does, so the UI can render a decision rather than a symptom.
func TestListMigrationsExplainsItself(t *testing.T) {
	r, api := setupAPI(t)
	token := loginToken(t, r)
	if err := api.DB.Create(&models.Manager{Name: "Lidarr", Type: models.ManagerTypeLidarr, Enabled: true,
		LidarrBaseURL: "http://127.0.0.1:1", LidarrAPIKey: "k"}).Error; err != nil {
		t.Fatalf("create Lidarr manager: %v", err)
	}

	if err := api.DB.Create(&models.CollectionReleaseGroup{
		MBID: "rg-ghost", ArtistMBID: "artist-1", Title: "Heatstroke", InCatalog: true,
	}).Error; err != nil {
		t.Fatalf("create release-group: %v", err)
	}
	if err := api.DB.Create(&models.MusicbrainzMigration{
		EntityType: models.MigrationEntityReleaseGroup,
		OldMBID:    "rg-ghost",
		Kind:       models.MigrationKindDeleted,
		Status:     models.MigrationStatusPending,
		Name:       "Heatstroke",
	}).Error; err != nil {
		t.Fatalf("create migration: %v", err)
	}

	w := do(r, "GET", "/api/v1/migrations?status=pending", token, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("code = %d, body %s", w.Code, w.Body.String())
	}
	var body struct {
		Migrations []struct {
			Problem             string `json:"problem"`
			Effect              string `json:"effect"`
			Blocker             string `json:"blocker"`
			FilesOnDisk         int    `json:"files_on_disk"`
			NeedsManagerRefresh bool   `json:"needs_manager_refresh"`
		} `json:"migrations"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(body.Migrations) != 1 {
		t.Fatalf("migrations = %d, want 1", len(body.Migrations))
	}
	row := body.Migrations[0]
	if row.Problem == "" || row.Effect == "" {
		t.Errorf("a pending row must say what is wrong and what approving does, got %+v", row)
	}
	if !row.NeedsManagerRefresh || row.Blocker == "" {
		t.Errorf("the manager's claim on this album must be visible before approving, got %+v", row)
	}
}

// The table can hold thousands of rows and every one of them costs the review queries
// that say what approving it would do, so a page is a page on the server.
func TestListMigrationsPages(t *testing.T) {
	r, api := setupAPI(t)
	token := loginToken(t, r)

	for _, id := range []string{"rel-1", "rel-2", "rel-3"} {
		seedMigration(t, api, models.MigrationEntityRelease, id, id+"-new", models.MigrationStatusPending)
	}

	w := do(r, "GET", "/api/v1/migrations?status=open&limit=2", token, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("code = %d, body %s", w.Code, w.Body.String())
	}
	var page struct {
		Migrations []models.MusicbrainzMigration `json:"migrations"`
		Total      int                           `json:"total"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil {
		t.Fatalf("decode: %v", err)
	}
	// The total is what makes the pager honest: the page itself cannot say whether
	// there are three more rows or three hundred.
	if len(page.Migrations) != 2 || page.Total != 3 {
		t.Errorf("page/total = %d/%d, want 2/3", len(page.Migrations), page.Total)
	}

	w = do(r, "GET", "/api/v1/migrations?status=open&limit=2&offset=2", token, nil)
	if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(page.Migrations) != 1 {
		t.Errorf("second page = %d rows, want 1", len(page.Migrations))
	}
}

// A decision nobody recorded is indistinguishable afterwards from the nightly pass
// having made it, which is exactly what the feed exists to settle.
func TestDecidingAMigrationLandsInActivity(t *testing.T) {
	r, api := setupAPI(t)
	token := loginToken(t, r)

	m := seedMigration(t, api, models.MigrationEntityRelease, "rel-old", "rel-new", models.MigrationStatusPending)
	m.Name = "Kid A"
	if err := api.DB.Save(&m).Error; err != nil {
		t.Fatalf("save: %v", err)
	}

	if w := do(r, "POST", "/api/v1/migrations/"+m.ID.String()+"/dismiss", token, nil); w.Code != http.StatusOK {
		t.Fatalf("dismiss code = %d, body %s", w.Code, w.Body.String())
	}

	var ev models.Event
	if err := api.DB.Where("type = ?", models.EventTypeMigration).First(&ev).Error; err != nil {
		t.Fatalf("no activity was recorded for the decision: %v", err)
	}
	if !strings.Contains(ev.Summary, "Kid A") {
		t.Errorf("summary = %q, want it to name what was decided", ev.Summary)
	}

	// And the entity row beneath it, so the feed can resolve the name, the artist and
	// the files the identifier stands for.
	var items []models.EventItem
	if err := api.DB.Where("event_id = ?", ev.ID).Find(&items).Error; err != nil {
		t.Fatalf("load items: %v", err)
	}
	if len(items) != 1 || items[0].Path != "rel-old" || items[0].Status != models.EventItemStatusDismissed {
		t.Errorf("detail rows = %+v, want one dismissed entity row for rel-old", items)
	}
}

// "Show me the files behind this identifier" — the link a migration row offers, asked
// of a page the user can act on rather than of a read-only detail row.
func TestListItemsFiltersByMBID(t *testing.T) {
	r, api := setupAPI(t)
	token := loginToken(t, r)

	lib := models.Library{Name: "L", Path: t.TempDir(), Enabled: true}
	if err := api.DB.Create(&lib).Error; err != nil {
		t.Fatalf("create library: %v", err)
	}
	for path, release := range map[string]string{"/m/a.flac": "rel-1", "/m/b.flac": "rel-2"} {
		if err := api.DB.Create(&models.LibraryItem{
			LibraryID: lib.ID, Path: path, Status: models.LibraryItemStatusOK, MBReleaseID: release,
		}).Error; err != nil {
			t.Fatalf("create item: %v", err)
		}
	}
	// An album reaches its files only through its editions, which is the resolution the
	// filter shares with GET /mb/:mbid/files.
	if err := api.DB.Create(&models.CollectionRelease{MBID: "rel-1", ReleaseGroupMBID: "rg-1"}).Error; err != nil {
		t.Fatalf("create edition: %v", err)
	}

	var page struct {
		Items []models.LibraryItem `json:"items"`
		Total int                  `json:"total"`
	}
	w := do(r, "GET", "/api/v1/library-items?mbid=rg-1", token, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("code = %d, body %s", w.Code, w.Body.String())
	}
	if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if page.Total != 1 || len(page.Items) != 1 || page.Items[0].MBReleaseID != "rel-1" {
		t.Errorf("filtered items = %+v (total %d), want just the album's file", page.Items, page.Total)
	}

	// An identifier nothing points at answers with nothing, rather than quietly
	// dropping the filter and showing the whole library under one album's name.
	w = do(r, "GET", "/api/v1/library-items?mbid=nobody", token, nil)
	if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if page.Total != 0 {
		t.Errorf("unknown identifier returned %d items, want none", page.Total)
	}
}

// TestArtistPageOffersTheRepair: the artist page states which of the artist's albums
// hold dead IDs and offers the same refresh the Migrations row does — and, with every
// manager's refresh turned off, refuses rather than queueing a pass that asks nobody.
func TestArtistPageOffersTheRepair(t *testing.T) {
	r, api := setupAPI(t)
	token := loginToken(t, r)
	// The 202 queues a repair job; wait it out so it cannot race TempDir's cleanup
	// (see TestApproveBlockedAlbumAsksTheManager).
	t.Cleanup(api.Scan.Wait)

	if err := api.DB.Create(&models.CollectionArtist{MBID: "artist-1", Name: "Some Band"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := api.DB.Create(&models.CollectionReleaseGroup{
		MBID: "rg-ghost", ArtistMBID: "artist-1", Title: "Heatstroke", InCatalog: true,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := api.DB.Create(&models.MusicbrainzMigration{
		EntityType: models.MigrationEntityReleaseGroup, OldMBID: "rg-ghost",
		Kind: models.MigrationKindDeleted, Status: models.MigrationStatusPending, Name: "Heatstroke",
	}).Error; err != nil {
		t.Fatal(err)
	}
	// A Lidarr that holds every request until the test is over, so the queued repair
	// is still in flight when the page is read back — the state being asserted.
	release := make(chan struct{})
	lidarr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		<-release
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(func() { close(release); lidarr.Close() })
	manager := models.Manager{Name: "Lidarr", Type: models.ManagerTypeLidarr, Enabled: true,
		LidarrBaseURL: lidarr.URL, LidarrAPIKey: "k", LidarrSkipArtistRefresh: true}
	if err := api.DB.Create(&manager).Error; err != nil {
		t.Fatal(err)
	}

	var page struct {
		Repair *struct {
			Albums []string `json:"albums"`
			HeldBy []string `json:"held_by"`
			Queued bool     `json:"queued"`
		} `json:"repair"`
	}
	read := func() {
		t.Helper()
		w := do(r, "GET", "/api/v1/artists/artist-1", token, nil)
		if w.Code != http.StatusOK {
			t.Fatalf("artist = %d: %s", w.Code, w.Body.String())
		}
		page.Repair = nil
		if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil {
			t.Fatal(err)
		}
	}

	read()
	if page.Repair == nil || len(page.Repair.Albums) != 1 || len(page.Repair.HeldBy) != 1 {
		t.Fatalf("repair = %+v, want the ghost album and the manager holding it", page.Repair)
	}
	if w := do(r, "POST", "/api/v1/artists/artist-1/repair-albums", token, nil); w.Code != http.StatusConflict {
		t.Errorf("repair with refresh turned off = %d, want 409", w.Code)
	}

	if err := api.DB.Model(&manager).Update("lidarr_skip_artist_refresh", false).Error; err != nil {
		t.Fatal(err)
	}
	if w := do(r, "POST", "/api/v1/artists/artist-1/repair-albums", token, nil); w.Code != http.StatusAccepted {
		t.Fatalf("repair = %d: %s", w.Code, w.Body.String())
	}
	read()
	if page.Repair == nil || !page.Repair.Queued || len(page.Repair.HeldBy) != 0 {
		t.Errorf("repair after asking = %+v, want it shown as in flight", page.Repair)
	}
}

// TestReleaseFilesSettlesANativeAlbum: the blocker "files on disk still resolve to this
// album" finally has a control. For a library Autotaggerr manages, one press marks the
// files for re-identification, re-derives the album as unowned and applies the change.
func TestReleaseFilesSettlesANativeAlbum(t *testing.T) {
	r, api := setupAPI(t)
	token := loginToken(t, r)

	lib := models.Library{Name: "Native", Path: t.TempDir(), Enabled: true}
	if err := api.DB.Create(&lib).Error; err != nil {
		t.Fatal(err)
	}
	for _, row := range []any{
		&models.CollectionArtist{MBID: "artist-1", Name: "Some Band"},
		&models.CollectionReleaseGroup{MBID: "rg-ghost", ArtistMBID: "artist-1", Title: "Heatstroke", Owned: true},
		&models.CollectionRelease{MBID: "rel-ghost", ReleaseGroupMBID: "rg-ghost", ArtistMBID: "artist-1"},
		&models.LibraryItem{LibraryID: lib.ID, Path: lib.Path + "/a.flac", MBReleaseID: "rel-ghost", Status: models.LibraryItemStatusOK},
	} {
		if err := api.DB.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	m := models.MusicbrainzMigration{EntityType: models.MigrationEntityReleaseGroup, OldMBID: "rg-ghost",
		Kind: models.MigrationKindDeleted, Status: models.MigrationStatusPending, Name: "Heatstroke"}
	if err := api.DB.Create(&m).Error; err != nil {
		t.Fatal(err)
	}

	w := do(r, "POST", "/api/v1/migrations/"+m.ID.String()+"/release-files", token, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("release-files = %d: %s", w.Code, w.Body.String())
	}
	var item models.LibraryItem
	if err := api.DB.Where("path = ?", lib.Path+"/a.flac").First(&item).Error; err != nil {
		t.Fatal(err)
	}
	if item.Status != models.LibraryItemStatusUnmatched || item.LastErrorTransient || item.MBReleaseID != "rel-ghost" {
		t.Errorf("item = %+v, want marked for re-identification with its old ID kept", item)
	}
	var settled models.MusicbrainzMigration
	if err := api.DB.First(&settled, "id = ?", m.ID).Error; err != nil {
		t.Fatal(err)
	}
	if settled.Status != models.MigrationStatusApplied {
		t.Errorf("migration status = %q (error %q), want applied", settled.Status, settled.Error)
	}

	if w := do(r, "POST", "/api/v1/migrations/"+m.ID.String()+"/release-files", token, nil); w.Code != http.StatusConflict {
		t.Errorf("a second press = %d, want 409 — nothing holds it now", w.Code)
	}
}

// TestReleaseFilesAsksTheManagerForItsFiles: files a manager governs would only get
// the dead ID back if marked, so the press queues the refresh-then-re-read job — or,
// with refresh turned off, says so instead of queueing a job that cannot help.
func TestReleaseFilesAsksTheManagerForItsFiles(t *testing.T) {
	r, api := setupAPI(t)
	token := loginToken(t, r)
	// The 202 queues a repair job; wait it out so it cannot race TempDir's cleanup
	// (see TestApproveBlockedAlbumAsksTheManager).
	t.Cleanup(api.Scan.Wait)

	release := make(chan struct{})
	lidarr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		<-release
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(func() { close(release); lidarr.Close() })
	manager := models.Manager{Name: "Lidarr", Type: models.ManagerTypeLidarr, Enabled: true,
		LidarrBaseURL: lidarr.URL, LidarrAPIKey: "k", LidarrSkipArtistRefresh: true}
	if err := api.DB.Create(&manager).Error; err != nil {
		t.Fatal(err)
	}
	lib := models.Library{Name: "Lidarr music", Path: t.TempDir(), Enabled: true, ManagerID: &manager.ID}
	if err := api.DB.Create(&lib).Error; err != nil {
		t.Fatal(err)
	}
	for _, row := range []any{
		&models.CollectionArtist{MBID: "artist-1", Name: "Some Band"},
		&models.CollectionReleaseGroup{MBID: "rg-ghost", ArtistMBID: "artist-1", Title: "Heatstroke", Owned: true, InCatalog: true},
		&models.CollectionRelease{MBID: "rel-ghost", ReleaseGroupMBID: "rg-ghost", ArtistMBID: "artist-1"},
		&models.LibraryItem{LibraryID: lib.ID, Path: lib.Path + "/a.flac", MBReleaseID: "rel-ghost", Status: models.LibraryItemStatusOK},
	} {
		if err := api.DB.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	m := models.MusicbrainzMigration{EntityType: models.MigrationEntityReleaseGroup, OldMBID: "rg-ghost",
		Kind: models.MigrationKindDeleted, Status: models.MigrationStatusPending, Name: "Heatstroke"}
	if err := api.DB.Create(&m).Error; err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/migrations/" + m.ID.String() + "/release-files"

	if w := do(r, "POST", path, token, nil); w.Code != http.StatusConflict {
		t.Fatalf("with refresh turned off = %d: %s, want 409", w.Code, w.Body.String())
	}
	if err := api.DB.Model(&manager).Update("lidarr_skip_artist_refresh", false).Error; err != nil {
		t.Fatal(err)
	}
	w := do(r, "POST", path, token, nil)
	if w.Code != http.StatusAccepted {
		t.Fatalf("release-files = %d: %s, want 202", w.Code, w.Body.String())
	}
	var item models.LibraryItem
	if err := api.DB.Where("path = ?", lib.Path+"/a.flac").First(&item).Error; err != nil {
		t.Fatal(err)
	}
	if item.Status != models.LibraryItemStatusOK {
		t.Errorf("a manager's file was marked (%q); it is the manager's to re-identify", item.Status)
	}
}

// TestMarkSameAlbum: a duplicate the sync could not pair — the old row out of the
// catalog, the new one in it — is settled by saying so. The wants follow the album to
// its new ID and the leftover row goes; an old row the manager still lists is refused,
// since the next sync would bring it back.
func TestMarkSameAlbum(t *testing.T) {
	r, api := setupAPI(t)
	token := loginToken(t, r)
	for _, row := range []any{
		&models.CollectionArtist{MBID: "artist-1", Name: "Some Band"},
		&models.CollectionReleaseGroup{MBID: "rg-old", ArtistMBID: "artist-1", Title: "Heatstroke"},
		&models.CollectionReleaseGroup{MBID: "rg-new", ArtistMBID: "artist-1", Title: "Heatstroke (Deluxe)", InCatalog: true},
		&models.CollectionReleaseGroup{MBID: "rg-listed", ArtistMBID: "artist-1", Title: "Listed", InCatalog: true},
		&models.CollectionDesire{ArtistMBID: "artist-1", ReleaseGroupMBID: "rg-old"},
	} {
		if err := api.DB.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}

	w := do(r, "POST", "/api/v1/artists/artist-1/release-groups/rg-listed/same-as", token, map[string]string{"release_group_mb_id": "rg-new"})
	if w.Code != http.StatusConflict {
		t.Errorf("an album the manager still lists = %d, want 409", w.Code)
	}

	w = do(r, "POST", "/api/v1/artists/artist-1/release-groups/rg-old/same-as", token, map[string]string{"release_group_mb_id": "rg-new"})
	if w.Code != http.StatusOK {
		t.Fatalf("same-as = %d: %s", w.Code, w.Body.String())
	}
	var n int64
	api.DB.Model(&models.CollectionReleaseGroup{}).Where("mb_id = ?", "rg-old").Count(&n)
	if n != 0 {
		t.Error("the leftover row was not retired")
	}
	var desire models.CollectionDesire
	if err := api.DB.First(&desire).Error; err != nil || desire.ReleaseGroupMBID != "rg-new" {
		t.Errorf("want = %+v (%v), want it moved to rg-new", desire, err)
	}
	var m models.MusicbrainzMigration
	if err := api.DB.Where("old_mb_id = ?", "rg-old").First(&m).Error; err != nil {
		t.Fatal(err)
	}
	if m.Source != models.MigrationSourceManual || m.SourceLabel() != "You" {
		t.Errorf("source = %q, want the change recorded as made by hand", m.Source)
	}
}

// TestMarkSameArtist: an artist Lidarr stopped listing whose re-key changed the name
// too cannot be paired by the sync, so a person picks the artist Lidarr lists now. The
// candidates come from the manager, the join applies at once, and the albums follow.
func TestMarkSameArtist(t *testing.T) {
	r, api := setupAPI(t)
	token := loginToken(t, r)
	lidarr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		_ = json.NewEncoder(w).Encode([]models.LidarrArtist{
			{ID: 1, ForeignArtistID: "art-kept", Name: "Kept"},
			{ID: 2, ForeignArtistID: "art-renamed", Name: "The New Name"},
		})
	}))
	t.Cleanup(lidarr.Close)
	if err := api.DB.Create(&models.Manager{Name: "Lidarr", Type: models.ManagerTypeLidarr, Enabled: true,
		LidarrBaseURL: lidarr.URL, LidarrAPIKey: "k"}).Error; err != nil {
		t.Fatal(err)
	}
	for _, row := range []any{
		&models.CollectionArtist{MBID: "art-kept", Name: "Kept", ManagedBy: models.ManagedByLidarr},
		&models.CollectionArtist{MBID: "art-old", Name: "Old Name", ManagedBy: models.ManagedByLidarr},
		&models.CollectionReleaseGroup{MBID: "rg-1", ArtistMBID: "art-old", Title: "Album"},
	} {
		if err := api.DB.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}

	w := do(r, "GET", "/api/v1/artists/art-old/manager-candidates", token, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("candidates = %d: %s", w.Code, w.Body.String())
	}
	var candidates []struct {
		MBID string `json:"mb_id"`
		Name string `json:"name"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &candidates); err != nil {
		t.Fatal(err)
	}
	if len(candidates) != 1 || candidates[0].MBID != "art-renamed" {
		t.Fatalf("candidates = %+v, want only the artist the collection does not hold", candidates)
	}

	w = do(r, "POST", "/api/v1/artists/art-old/same-as", token, map[string]string{"artist_mb_id": "art-renamed"})
	if w.Code != http.StatusOK {
		t.Fatalf("same-as = %d: %s", w.Code, w.Body.String())
	}
	var rg models.CollectionReleaseGroup
	if err := api.DB.Where("mb_id = ?", "rg-1").First(&rg).Error; err != nil || rg.ArtistMBID != "art-renamed" {
		t.Errorf("album artist = %q (%v), want it re-pointed at art-renamed", rg.ArtistMBID, err)
	}
	var m models.MusicbrainzMigration
	if err := api.DB.Where("old_mb_id = ?", "art-old").First(&m).Error; err != nil || m.Source != models.MigrationSourceManual {
		t.Errorf("migration = %+v (%v), want a manual artist redirect", m, err)
	}
}
