package modules

import (
	"crypto/md5"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/aunefyren/autotaggerr/models"
)

// NavidromeClient talks to Navidrome over its Subsonic API.
//
// Navidrome refreshes nothing by album. It scans, and a quick scan re-reads only the
// folders whose files changed, so a refresh is one quick scan of the linked library
// however many albums a run touched. The scan could be aimed at the album folders, but
// those are named relative to Navidrome's own library root, and a folder it does not
// have is answered "ok" and only logged there: a wrong guess would refresh nothing and
// report success.
type NavidromeClient struct {
	// ServerID and Name are the media server row this client was built from.
	ServerID string
	Name     string
	BaseURL  string
	// WebURL is where a browser reaches the server; empty means BaseURL.
	WebURL string
	// Username and Token are a login. With no user name the token is an API key.
	Username string
	Token    string
	HTTP     *http.Client
	// SectionKey is the Navidrome library ID; empty is every library.
	SectionKey string
	// ScanWait is how long to wait for a scan already running, and ScanPoll how often
	// to look: Navidrome runs one scan at a time and drops a request made during one.
	ScanWait, ScanPoll time.Duration
}

// Subsonic error codes this client words itself.
const (
	subsonicErrBadLogin   = 40
	subsonicErrBadAPIKey  = 44
	subsonicErrNotAllowed = 50
)

type subsonicError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *subsonicError) Error() string {
	return fmt.Sprintf("%s (Subsonic error %d)", e.Message, e.Code)
}

// subsonicResponse is the part of the Subsonic answers read here.
type subsonicResponse struct {
	Status     string         `json:"status"`
	Error      *subsonicError `json:"error"`
	ScanStatus struct {
		Scanning bool `json:"scanning"`
	} `json:"scanStatus"`
	MusicFolders struct {
		MusicFolder []struct {
			ID   int    `json:"id"`
			Name string `json:"name"`
		} `json:"musicFolder"`
	} `json:"musicFolders"`
	Users struct {
		User []struct {
			AdminRole bool `json:"adminRole"`
		} `json:"user"`
	} `json:"users"`
	SearchResult3 struct {
		Album []struct {
			ID            string `json:"id"`
			MusicBrainzID string `json:"musicBrainzId"`
		} `json:"album"`
	} `json:"searchResult3"`
}

// NewNavidromeServer builds the client for a media server row.
func NewNavidromeServer(row models.MediaServer) *NavidromeClient {
	return &NavidromeClient{
		ServerID: row.ID.String(),
		Name:     row.Name,
		BaseURL:  strings.TrimRight(strings.TrimSpace(row.BaseURL), "/"),
		WebURL:   strings.TrimRight(strings.TrimSpace(row.WebURL), "/"),
		Username: row.Username,
		Token:    row.Token,
		// startScan itself waits up to three seconds for the scan to begin.
		HTTP: &http.Client{Timeout: 15 * time.Second},
		// Short, because an interactive re-tag waits for it inside its request.
		ScanWait: 30 * time.Second,
		ScanPoll: time.Second,
	}
}

func (n *NavidromeClient) Kind() string  { return models.MediaServerTypeNavidrome }
func (n *NavidromeClient) RowID() string { return n.ServerID }

func (n *NavidromeClient) DisplayName() string {
	if n.Name != "" {
		return n.Name
	}
	return "Navidrome"
}

func (n *NavidromeClient) ForSection(sectionKey string) MediaServerClient {
	scoped := *n
	scoped.SectionKey = strings.TrimSpace(sectionKey)
	return &scoped
}

// call makes one Subsonic request. Everything goes in a POST body: a URL ends up in
// error messages and proxy logs, and these parameters carry the credentials.
func (n *NavidromeClient) call(endpoint string, params url.Values) (*subsonicResponse, error) {
	form := url.Values{"v": {"1.16.1"}, "c": {"autotaggerr"}, "f": {"json"}}
	for key, values := range params {
		form[key] = values
	}
	if n.Username == "" {
		form.Set("apiKey", n.Token)
	} else {
		salt := make([]byte, 8)
		if _, err := rand.Read(salt); err != nil {
			return nil, err
		}
		s := hex.EncodeToString(salt)
		// The Subsonic protocol's own login: md5(password + salt).
		sum := md5.Sum([]byte(n.Token + s))
		form.Set("u", n.Username)
		form.Set("s", s)
		form.Set("t", hex.EncodeToString(sum[:]))
	}
	resp, err := n.HTTP.PostForm(n.BaseURL+"/rest/"+endpoint, form)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	var out struct {
		Response *subsonicResponse `json:"subsonic-response"`
	}
	if err := json.Unmarshal(body, &out); err != nil || out.Response == nil {
		return nil, fmt.Errorf("navidrome %s: HTTP %d, not a Subsonic answer — check the base URL", endpoint, resp.StatusCode)
	}
	if out.Response.Status == "ok" {
		return out.Response, nil
	}
	if out.Response.Error == nil {
		return nil, fmt.Errorf("navidrome %s failed without saying why", endpoint)
	}
	switch out.Response.Error.Code {
	case subsonicErrBadLogin, subsonicErrBadAPIKey:
		return nil, fmt.Errorf("navidrome refused the credentials: %w", out.Response.Error)
	case subsonicErrNotAllowed:
		return nil, fmt.Errorf("navidrome only lets administrators do this: %w", out.Response.Error)
	}
	return nil, fmt.Errorf("navidrome %s: %w", endpoint, out.Response.Error)
}

// HealthCheck logs in and checks the user is an administrator, because only one may
// start a scan. A plain ping would call a server healthy that refuses every refresh.
func (n *NavidromeClient) HealthCheck() (bool, error) {
	resp, err := n.call("getUsers", nil)
	if err != nil {
		return false, err
	}
	// Some versions answer any user with themselves, others refuse a non-administrator.
	if len(resp.Users.User) == 0 || !resp.Users.User[0].AdminRole {
		return false, errors.New("the Navidrome user is not an administrator, and only one can start a scan")
	}
	return true, nil
}

// MusicSections lists the Navidrome libraries the user can see. The API does not say
// which folder each one scans.
func (n *NavidromeClient) MusicSections() ([]models.MediaServerSection, error) {
	resp, err := n.call("getMusicFolders", nil)
	if err != nil {
		return nil, err
	}
	out := make([]models.MediaServerSection, 0, len(resp.MusicFolders.MusicFolder))
	for _, folder := range resp.MusicFolders.MusicFolder {
		out = append(out, models.MediaServerSection{Key: strconv.Itoa(folder.ID), Title: folder.Name})
	}
	return out, nil
}

// AlbumKey is "<library>:<release>". The library is what gets scanned; the release only
// gives each album its own row in Activity. Nothing is looked up, so it never fails.
func (n *NavidromeClient) AlbumKey(q AlbumQuery) (string, error) {
	return n.SectionKey + ":" + q.ReleaseID, nil
}

// RefreshAlbums covers every album with one scan of the libraries they are in, so they
// succeed or fail together.
func (n *NavidromeClient) RefreshAlbums(keys []string) []error {
	seen := map[string]bool{}
	var sections []string
	for _, key := range keys {
		section, _, _ := strings.Cut(key, ":")
		if !seen[section] {
			seen[section] = true
			sections = append(sections, section)
		}
	}
	err := n.scan(sections)
	errs := make([]error, len(keys))
	for i := range errs {
		errs[i] = err
	}
	return errs
}

func (n *NavidromeClient) ScanSections() error { return n.scan([]string{n.SectionKey}) }

func (n *NavidromeClient) RefreshScans() bool { return true }

// scan starts a quick scan of these libraries, or of all of them when one is "". It
// first waits for a scan already running: that one may have passed the changed folders
// before they changed, and Navidrome drops a request made meanwhile while answering ok.
func (n *NavidromeClient) scan(sections []string) error {
	for waited := time.Duration(0); ; waited += n.ScanPoll {
		status, err := n.call("getScanStatus", nil)
		if err != nil {
			return err
		}
		if !status.ScanStatus.Scanning {
			break
		}
		if waited >= n.ScanWait {
			return fmt.Errorf("navidrome was still busy with another scan after %s; its next scan picks the changes up", n.ScanWait)
		}
		time.Sleep(n.ScanPoll)
	}
	params := url.Values{}
	for _, section := range sections {
		if section == "" {
			params.Del("target")
			break
		}
		// "<library>:<folder>", and no folder is the whole library.
		params.Add("target", section+":")
	}
	_, err := n.call("startScan", params)
	return err
}

// AlbumLink finds the album by its MusicBrainz release ID, which the tags carry.
func (n *NavidromeClient) AlbumLink(q AlbumQuery) (string, error) {
	if q.ReleaseID == "" {
		return "", nil
	}
	params := url.Values{"query": {q.ReleaseID}, "artistCount": {"0"}, "songCount": {"0"}, "albumCount": {"5"}}
	if n.SectionKey != "" {
		params.Set("musicFolderId", n.SectionKey)
	}
	resp, err := n.call("search3", params)
	if err != nil {
		return "", err
	}
	base := n.WebURL
	if base == "" {
		base = n.BaseURL
	}
	for _, album := range resp.SearchResult3.Album {
		if strings.EqualFold(album.MusicBrainzID, q.ReleaseID) {
			return base + "/app/#/album/" + url.PathEscape(album.ID) + "/show", nil
		}
	}
	return "", nil
}
