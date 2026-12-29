package modules

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestConnectionErrorsNameNoSecret: a server that cannot be reached is an everyday
// error, shown in the UI and written to the log, so it must not carry the credentials.
func TestConnectionErrorsNameNoSecret(t *testing.T) {
	const secret = "s3cr3t-value"
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()

	plex := NewPlexClient(srv.URL, secret)
	errs := map[string]error{
		"plex refresh": plex.RefreshAlbum("/library/metadata/1"),
		"plex scan":    plex.InSection("4").ScanSections(),
	}
	_, errs["plex sections"] = plex.MusicSections()
	_, errs["plex health"] = plex.HealthCheck()
	_, errs["plex accounts"] = plex.Accounts()
	_, errs["sabnzbd"] = NewSABnzbdClient(srv.URL, secret).HealthCheck()
	_, errs["fanart"] = fetchFanartImage(ArtworkProviders{FanartBaseURL: srv.URL, FanartAPIKey: secret}, "mbid", "thumb")
	for name, err := range errs {
		if err == nil {
			t.Errorf("%s: a dead server gave no error", name)
		} else if strings.Contains(err.Error(), secret) || !strings.Contains(err.Error(), "refused") {
			t.Errorf("%s: %v; want the reason without the secret", name, err)
		}
	}
}

// TestPlexTokenStaysOnItsHost: the token is on every request in a header, never the URL,
// and a redirect to another host does not take it along.
func TestPlexTokenStaysOnItsHost(t *testing.T) {
	var got []string
	portal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, "portal:"+r.Header.Get("X-Plex-Token"))
	}))
	t.Cleanup(portal.Close)
	client := newPlexServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.RawQuery, "tok") {
			t.Errorf("token in the URL: %s", r.URL)
		}
		got = append(got, r.URL.Path+":"+r.Header.Get("X-Plex-Token"))
		switch r.URL.Path {
		case "/library/sections/4/refresh":
			http.Redirect(w, r, "/moved", http.StatusFound)
		case "/library/sections/5/refresh":
			http.Redirect(w, r, strings.Replace(portal.URL, "127.0.0.1", "localhost", 1), http.StatusFound)
		}
	}))
	for _, section := range []string{"4", "5"} {
		if err := client.InSection(section).ScanSections(); err != nil {
			t.Fatal(err)
		}
	}
	want := "/library/sections/4/refresh:tok /moved:tok /library/sections/5/refresh:tok portal:"
	if strings.Join(got, " ") != want {
		t.Errorf("requests = %v, want %s", got, want)
	}

	loop := newPlexServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/again", http.StatusFound)
	}))
	if _, err := loop.HealthCheck(); err == nil || !strings.Contains(err.Error(), "redirects") {
		t.Errorf("a redirect loop = %v", err)
	}
}
