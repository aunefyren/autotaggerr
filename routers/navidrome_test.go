package routers

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aunefyren/autotaggerr/models"
)

// TestNavidromeMediaServer: a Navidrome server is added, tested and listed like a Plex
// one; its type is fixed once saved, and it cannot be used as a source of Plex accounts.
func TestNavidromeMediaServer(t *testing.T) {
	r, api := setupAPI(t)
	token := loginToken(t, r)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"subsonic-response":{"status":"ok","users":{"user":[{"adminRole":true}]},"musicFolders":{"musicFolder":[{"id":1,"name":"Music Library"}]}}}`)
	}))
	t.Cleanup(srv.Close)

	if w := do(r, http.MethodPost, "/api/v1/media-servers", token, map[string]any{"name": "X", "type": "winamp", "base_url": srv.URL, "token": "x"}); w.Code != http.StatusBadRequest {
		t.Errorf("an unknown type = %d, want 400", w.Code)
	}
	w := do(r, http.MethodPost, "/api/v1/media-servers", token, map[string]any{"name": "ND", "type": "navidrome", "base_url": srv.URL, "username": " admin ", "token": "sekrit"})
	if w.Code != http.StatusCreated || strings.Contains(w.Body.String(), "sekrit") {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}
	var row models.MediaServer
	if err := json.Unmarshal(w.Body.Bytes(), &row); err != nil {
		t.Fatal(err)
	}
	if row.Type != models.MediaServerTypeNavidrome || row.Username != "admin" {
		t.Errorf("created = %+v", row)
	}
	path := "/api/v1/media-servers/" + row.ID.String()
	if w := do(r, http.MethodPost, path+"/test", token, nil); !strings.Contains(w.Body.String(), `"healthy":true`) {
		t.Errorf("test = %s", w.Body.String())
	}
	if w := do(r, http.MethodGet, path+"/sections", token, nil); !strings.Contains(w.Body.String(), "Music Library") {
		t.Errorf("sections = %s", w.Body.String())
	}
	if w := do(r, http.MethodPut, path, token, map[string]any{"type": "plex"}); w.Code != http.StatusBadRequest {
		t.Errorf("changing the type = %d, want 400", w.Code)
	}
	if w := do(r, http.MethodPut, path, token, map[string]any{"type": "navidrome", "username": ""}); w.Code != http.StatusOK {
		t.Errorf("edit = %d %s", w.Code, w.Body.String())
	}
	if w := do(r, http.MethodGet, path+"/accounts", token, nil); w.Code != http.StatusBadRequest {
		t.Errorf("accounts = %d, want 400", w.Code)
	}
	if w := do(r, http.MethodPost, "/api/v1/listening/accounts", token, map[string]any{"source": "plex", "media_server_id": row.ID.String(), "plex_account_id": "1"}); w.Code != http.StatusBadRequest {
		t.Errorf("a Plex account on Navidrome = %d, want 400", w.Code)
	}

	// A row of a type this version does not know answers rather than panicking.
	api.DB.Model(&models.MediaServer{}).Where("id = ?", row.ID).Update("type", "jellyfin")
	if w := do(r, http.MethodPost, path+"/test", token, nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "unknown media server type") {
		t.Errorf("unknown type test = %d %s", w.Code, w.Body.String())
	}
}
