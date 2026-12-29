package modules

import (
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aunefyren/autotaggerr/models"
)

// fakeNavidrome answers each Subsonic endpoint with a canned body (the inside of
// subsonic-response, status included) and records the form of every request.
type fakeNavidrome struct {
	mu      sync.Mutex
	answers map[string]string
	// busy is how many getScanStatus answers still say a scan is running.
	busy  int
	calls map[string][]url.Values
}

func (f *fakeNavidrome) client(t *testing.T) *NavidromeClient {
	t.Helper()
	f.calls = map[string][]url.Values{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.RawQuery != "" {
			t.Errorf("%s %s: credentials belong in a POST body", r.Method, r.URL)
		}
		_ = r.ParseForm()
		f.mu.Lock()
		defer f.mu.Unlock()
		endpoint := strings.TrimPrefix(r.URL.Path, "/rest/")
		f.calls[endpoint] = append(f.calls[endpoint], r.PostForm)
		body, ok := f.answers[endpoint]
		if endpoint == "getScanStatus" && !ok {
			body = fmt.Sprintf(`"status":"ok","scanStatus":{"scanning":%t}`, f.busy > 0)
			f.busy--
		} else if !ok {
			body = `"status":"ok"`
		}
		fmt.Fprintf(w, `{"subsonic-response":{%s}}`, body)
	}))
	t.Cleanup(srv.Close)
	client := NewNavidromeServer(models.MediaServer{Name: "ND", BaseURL: srv.URL + "/", Token: "nds_key"})
	client.ScanPoll = time.Millisecond
	client.ScanWait = 20 * time.Millisecond
	return client
}

// TestNavidromeRefreshIsOneScan: however many albums changed, Navidrome is asked once,
// for the libraries they are in, and every album shares the outcome.
func TestNavidromeRefreshIsOneScan(t *testing.T) {
	f := &fakeNavidrome{busy: 2}
	client := f.client(t)
	key := func(section, release string) string {
		k, err := client.ForSection(section).AlbumKey(AlbumQuery{ReleaseID: release})
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	errs := client.RefreshAlbums([]string{key("1", "a"), key("1", "b"), key(" 2 ", "c")})
	if len(errs) != 3 || errs[0] != nil || errs[1] != nil || errs[2] != nil {
		t.Fatalf("errs = %v", errs)
	}
	scans := f.calls["startScan"]
	if len(scans) != 1 || !reflect.DeepEqual(scans[0]["target"], []string{"1:", "2:"}) {
		t.Errorf("scans = %v, want one of libraries 1 and 2", scans)
	}
	if n := len(f.calls["getScanStatus"]); n != 3 {
		t.Errorf("scan status asked %d times, want until the running scan ended", n)
	}

	// A link to every library scans everything, whatever else is queued.
	client.RefreshAlbums([]string{key("1", "a"), key("", "b")})
	if scans = f.calls["startScan"]; len(scans) != 2 || scans[1]["target"] != nil {
		t.Errorf("scans = %v, want the second without a target", scans)
	}
	if err := client.ForSection("3").ScanSections(); err != nil {
		t.Fatal(err)
	}
	if scans = f.calls["startScan"]; len(scans) != 3 || scans[2].Get("target") != "3:" {
		t.Errorf("scans = %v, want library 3 alone", scans)
	}
}

// TestNavidromeBusyScanFails: Navidrome drops a scan asked for during another and still
// answers ok, so one that never ends is a failure and not a refresh.
func TestNavidromeBusyScanFails(t *testing.T) {
	f := &fakeNavidrome{busy: 1000}
	client := f.client(t)
	errs := client.RefreshAlbums([]string{"1:a", "1:b"})
	if len(errs) != 2 || errs[0] == nil || errs[1] == nil || !strings.Contains(errs[0].Error(), "busy") {
		t.Errorf("errs = %v, want both busy", errs)
	}
	if len(f.calls["startScan"]) != 0 {
		t.Error("a scan was asked for that Navidrome would have dropped")
	}
}

func TestNavidromeLogin(t *testing.T) {
	f := &fakeNavidrome{answers: map[string]string{"getUsers": `"status":"ok","users":{"user":[{"adminRole":true}]}`}}
	client := f.client(t)
	if ok, err := client.HealthCheck(); !ok || err != nil {
		t.Fatalf("health = %v, %v", ok, err)
	}
	form := f.calls["getUsers"][0]
	if form.Get("apiKey") != "nds_key" || form.Has("u") {
		t.Errorf("api key login = %v; Navidrome refuses a key beside a user", form)
	}

	client.Username, client.Token = "admin", "secret"
	if ok, err := client.HealthCheck(); !ok || err != nil {
		t.Fatalf("health = %v, %v", ok, err)
	}
	form = f.calls["getUsers"][1]
	sum := md5.Sum([]byte("secret" + form.Get("s")))
	if form.Get("u") != "admin" || form.Get("t") != hex.EncodeToString(sum[:]) || form.Has("apiKey") || form.Has("p") {
		t.Errorf("password login = %v", form)
	}
}

// TestNavidromeHealthNamesTheProblem: each way the connection can be useless says which.
func TestNavidromeHealthNamesTheProblem(t *testing.T) {
	for want, answer := range map[string]string{
		"not an administrator":     `"status":"ok","users":{"user":[{"adminRole":false}]}`,
		"only lets administrators": `"status":"failed","error":{"code":50,"message":"no"}`,
		"refused the credentials":  `"status":"failed","error":{"code":40,"message":"Wrong username or password"}`,
		"Subsonic error 70":        `"status":"failed","error":{"code":70,"message":"gone"}`,
		"without saying why":       `"status":"failed"`,
	} {
		f := &fakeNavidrome{answers: map[string]string{"getUsers": answer}}
		if ok, err := f.client(t).HealthCheck(); ok || err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: health = %v, %v", want, ok, err)
		}
	}

	html := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "<html>") }))
	client := NewNavidromeServer(models.MediaServer{BaseURL: html.URL, Token: "nds_key"})
	if _, err := client.HealthCheck(); err == nil || !strings.Contains(err.Error(), "base URL") {
		t.Errorf("a web page = %v", err)
	}
	html.Close()
	_, err := client.HealthCheck()
	if err == nil || strings.Contains(err.Error(), "nds_key") {
		t.Errorf("a dead server = %v, want an error without the key", err)
	}
	for _, refreshErr := range client.RefreshAlbums([]string{"1:a"}) {
		if refreshErr == nil {
			t.Error("a dead server refreshed an album")
		}
	}
	if client.DisplayName() != "Navidrome" {
		t.Errorf("unnamed server shown as %q", client.DisplayName())
	}
}

func TestNavidromeSectionsAndLinks(t *testing.T) {
	const release = "4a5c2b1e-0000-4000-8000-000000000001"
	f := &fakeNavidrome{answers: map[string]string{
		"getMusicFolders": `"status":"ok","musicFolders":{"musicFolder":[{"id":1,"name":"Music"},{"id":2,"name":"Live"}]}`,
		"search3":         `"status":"ok","searchResult3":{"album":[{"id":"x","musicBrainzId":"other"},{"id":"al/1","musicBrainzId":"` + release + `"}]}`,
	}}
	client := f.client(t)
	sections, err := client.MusicSections()
	if err != nil || len(sections) != 2 || sections[1].Key != "2" || sections[1].Title != "Live" {
		t.Errorf("sections = %+v, %v", sections, err)
	}

	link, err := client.ForSection("2").AlbumLink(AlbumQuery{ReleaseID: release})
	if err != nil || link != client.BaseURL+"/app/#/album/al%2F1/show" {
		t.Errorf("link = %q, %v", link, err)
	}
	if form := f.calls["search3"][0]; form.Get("musicFolderId") != "2" || form.Get("query") != release {
		t.Errorf("search = %v", form)
	}
	client.WebURL = "https://music.example.com"
	if link, _ = client.AlbumLink(AlbumQuery{ReleaseID: release}); !strings.HasPrefix(link, "https://music.example.com/app/#/album/") {
		t.Errorf("link = %q, want the link address", link)
	}
	// An album Navidrome does not hold has no link rather than a near match.
	if link, err = client.AlbumLink(AlbumQuery{ReleaseID: "4a5c2b1e-0000-4000-8000-000000000002"}); link != "" || err != nil {
		t.Errorf("missing album = %q, %v", link, err)
	}
	if link, err = client.AlbumLink(AlbumQuery{}); link != "" || err != nil {
		t.Errorf("no release = %q, %v", link, err)
	}
}

// TestSendAlbumRefreshesKeepsOrder: albums are grouped per server to be sent, and each
// error still lands on the album it belongs to.
func TestSendAlbumRefreshesKeepsOrder(t *testing.T) {
	good, busy := &fakeNavidrome{}, &fakeNavidrome{busy: 1000}
	servers := map[string]MediaServerClient{"good": good.client(t), "busy": busy.client(t)}
	errs := SendAlbumRefreshes([]AlbumRefresh{
		{ServerID: "busy", Key: "1:a"}, {ServerID: "good", Key: "1:a"}, {ServerID: "gone", Key: "1:a"}, {ServerID: "good", Key: "1:b"},
	}, servers)
	if errs[0] == nil || errs[1] != nil || errs[2] != ErrMediaServerGone || errs[3] != nil {
		t.Errorf("errs = %v", errs)
	}
	if n := len(good.calls["startScan"]); n != 1 {
		t.Errorf("%d scans for two albums on one server, want 1", n)
	}
}
