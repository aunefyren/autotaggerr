package process

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/aunefyren/autotaggerr/events"
	"github.com/aunefyren/autotaggerr/models"
	"github.com/aunefyren/autotaggerr/modules"
)

// TestNavidromeRefreshIsNotScannedTwice: Navidrome's refresh is already a scan of the
// library, so an import that flushes and then asks for a scan sends one, not two. When
// the refresh failed, or nothing was flushed, the scan is still asked for.
func TestNavidromeRefreshIsNotScannedTwice(t *testing.T) {
	db := newTestDB(t)
	var scans atomic.Int32
	var refuse atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/startScan") {
			if refuse.Load() {
				fmt.Fprint(w, `{"subsonic-response":{"status":"failed","error":{"code":50,"message":"no"}}}`)
				return
			}
			scans.Add(1)
		}
		fmt.Fprint(w, `{"subsonic-response":{"status":"ok"}}`)
	}))
	t.Cleanup(server.Close)
	row := models.MediaServer{Name: "ND", Type: models.MediaServerTypeNavidrome, Enabled: true, BaseURL: server.URL, Token: "nds_key"}
	library := models.Library{Name: "Music", Path: "/music", Enabled: true}
	for _, r := range []any{&row, &library} {
		if err := db.Create(r).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Create(&models.LibraryMediaServer{LibraryID: library.ID, MediaServerID: row.ID, SectionKey: "1"}).Error; err != nil {
		t.Fatal(err)
	}
	r := NewRunner(db, models.ConfigStruct{AutotaggerrVersion: "test"})
	flush := func() map[string]bool {
		set := modules.NewAlbumRefreshSet()
		set.Add(row.ID.String(), "Spirit of Eden", "1:a")
		set.Add(row.ID.String(), "Laughing Stock", "1:b")
		return r.flushMediaServers(set, events.Begin(db, models.EventTypeProcess, "Processing music"))
	}

	if warnings := r.scanMediaServers(library, flush()); len(warnings) != 0 || scans.Load() != 1 {
		t.Errorf("scans = %d, warnings = %v; want one scan for both", scans.Load(), warnings)
	}
	if r.scanMediaServers(library, nil); scans.Load() != 2 {
		t.Errorf("scans = %d, want one more when nothing was flushed", scans.Load())
	}
	refuse.Store(true)
	if warnings := r.scanMediaServers(library, flush()); len(warnings) != 1 || !strings.Contains(warnings[0], "administrators") {
		t.Errorf("warnings = %v, want the refusal reported", warnings)
	}
}
