package modules

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/aunefyren/autotaggerr/models"
)

// sharedRelease is an album two artists are credited with, in an edition that has a
// disambiguation.
func sharedRelease(t *testing.T) models.MusicBrainzReleaseResponse {
	t.Helper()
	credit := `[{"name":"Ann Old","joinphrase":" feat. ","artist":{"id":"a1","name":"Ann Bee","sort-name":"Bee, Ann"}},
		{"name":"Bob Cee","artist":{"id":"a2","name":"Bob Cee","sort-name":"Cee, Bob"}}]`
	var release models.MusicBrainzReleaseResponse
	if err := json.Unmarshal([]byte(`{"id":"rel","title":"Shared","disambiguation":" deluxe edition ","artist-credit":`+credit+`,
		"release-group":{"id":"rg","title":"Shared","primary-type":"Album"},
		"media":[{"position":1,"tracks":[{"id":"t1","position":1,"title":"Song","artist-credit":`+credit+`}]}]}`), &release); err != nil {
		t.Fatal(err)
	}
	return release
}

func buildShared(t *testing.T, release models.MusicBrainzReleaseResponse, settings models.TaggerSettings) models.FileTags {
	t.Helper()
	tags, err := BuildFileTags(release.Media[0].Tracks[0], release.Media[0], release, settings)
	if err != nil {
		t.Fatal(err)
	}
	return tags
}

// TestFullAlbumArtist: ALBUMARTIST is the first artist unless the profile asks for the
// whole credit, which is then joined exactly as ARTIST is. ALBUMARTISTS lists both
// artists either way.
func TestFullAlbumArtist(t *testing.T) {
	release := sharedRelease(t)
	custom := models.TaggerSettings{UseCurrentArtistName: true, UseCustomArtistDelimiter: true, CustomArtistDelimiter: " & "}
	fullCustom := custom
	fullCustom.FullAlbumArtist = true
	for _, tc := range []struct {
		name       string
		settings   models.TaggerSettings
		want, sort string
	}{
		{"first, as credited", models.TaggerSettings{}, "Ann Old", "Bee, Ann"},
		{"first, current name", custom, "Ann Bee", "Bee, Ann"},
		{"full, MusicBrainz's join phrase", models.TaggerSettings{FullAlbumArtist: true}, "Ann Old feat. Bob Cee", "Bee, Ann feat. Cee, Bob"},
		{"full, the profile's delimiter", fullCustom, "Ann Bee & Bob Cee", "Bee, Ann & Cee, Bob"},
	} {
		got := buildShared(t, release, tc.settings)
		if got.AlbumArtist != tc.want || got.AlbumArtistSort != tc.sort {
			t.Errorf("%s: album artist %q / sort %q, want %q / %q", tc.name, got.AlbumArtist, got.AlbumArtistSort, tc.want, tc.sort)
		}
		if len(got.AlbumArtists) != 2 {
			t.Errorf("%s: album artists = %v, want both", tc.name, got.AlbumArtists)
		}
	}

	// A redundant ARTIST is one that repeats ALBUMARTIST, whichever form that takes.
	redundant := models.TaggerSettings{IgnoreRedundantContributingArtists: true}
	if got := buildShared(t, release, redundant); got.Artist == "" {
		t.Error("ARTIST names a guest the album artist does not, and was dropped")
	}
	redundant.FullAlbumArtist = true
	if got := buildShared(t, release, redundant); got.Artist != "" {
		t.Errorf("ARTIST = %q repeats the full album artist, want it dropped", got.Artist)
	}
}

// TestOptionalTagsRoundTrip: the per-artist sort names and the release comment reach
// real files, converge on the second write, and are left alone — even by remove_values —
// under a profile that does not write them.
func TestOptionalTagsRoundTrip(t *testing.T) {
	release := sharedRelease(t)
	on := models.TaggerSettings{ArtistSortLists: true, ReleaseComment: true, MP3MultiValueTags: true}
	off := models.TaggerSettings{RemoveValues: true, MP3MultiValueTags: true}

	for ext, comment := range map[string]string{".mp3": "MUSICBRAINZ ALBUM COMMENT", ".flac": "MUSICBRAINZ_ALBUMCOMMENT"} {
		t.Run(ext, func(t *testing.T) {
			if ext == ".flac" {
				requireTool(t, "metaflac")
			}
			path := synthAudio(t, ext)
			write := func(settings models.TaggerSettings) (bool, int) {
				t.Helper()
				unchanged, written, _, err := SetFileTags(path, buildShared(t, release, settings), settings)
				if err != nil {
					t.Fatal(err)
				}
				return unchanged, written
			}
			check := func(when string) {
				t.Helper()
				tags, err := ReadFileTagMap(path)
				if err != nil {
					t.Fatal(err)
				}
				sorts := []string{"Bee, Ann", "Cee, Bob"}
				if !reflect.DeepEqual(tags["ARTISTSSORT"], sorts) || !reflect.DeepEqual(tags["ALBUMARTISTSSORT"], sorts) {
					t.Errorf("%s: sorts = %q / %q, want %q in both", when, tags["ARTISTSSORT"], tags["ALBUMARTISTSSORT"], sorts)
				}
				if got := firstTag(tags, comment); got != "deluxe edition" {
					t.Errorf("%s: %s = %q", when, comment, got)
				}
			}

			write(on)
			check("written")
			if unchanged, written := write(on); !unchanged || written != 0 {
				t.Errorf("second write = unchanged %v, written %d; want a no-op", unchanged, written)
			}
			write(off)
			check("after a profile that does not write them")

			// Written, but this edition has none: remove_values clears the stale one.
			plain := release
			plain.Disambiguation = ""
			clearing := on
			clearing.RemoveValues = true
			if _, _, _, err := SetFileTags(path, buildShared(t, plain, clearing), clearing); err != nil {
				t.Fatal(err)
			}
			if tags, _ := ReadFileTagMap(path); firstTag(tags, comment) != "" {
				t.Errorf("stale comment = %q, want it cleared", firstTag(tags, comment))
			}
		})
	}
}

// TestPlexFindsAlbumUnderEitherAlbumArtist: Plex files an album under whatever
// ALBUMARTIST said when it last read the files, so a profile writing the full credit
// has to be found both before and after Plex has seen the change.
func TestPlexFindsAlbumUnderEitherAlbumArtist(t *testing.T) {
	names := AlbumArtistNames(sharedRelease(t), models.TaggerSettings{FullAlbumArtist: true})
	if want := []string{"Ann Old", "Ann Old feat. Bob Cee"}; !reflect.DeepEqual(names, want) {
		t.Fatalf("names = %q, want %q", names, want)
	}
	if got := AlbumArtistNames(sharedRelease(t), models.TaggerSettings{}); !reflect.DeepEqual(got, names[:1]) {
		t.Errorf("names with the first artist only = %q", got)
	}
	for _, filedUnder := range names {
		client := newPlexServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body := ""
			switch {
			case r.URL.Path == "/library/sections":
				body = `<Directory key="1" title="Music" type="artist"/>`
			case strings.HasSuffix(r.URL.Path, "/children"):
				body = `<Track title="t"><Media><Part file="/data/music/Artist/Album (2020)/01 Song.flac"/></Media></Track>`
			case r.URL.Query().Get("type") == "9" && r.URL.Query().Get("artist.title") == filedUnder:
				body = fmt.Sprintf(`<Directory key="/library/metadata/10/children" title="Album" parentTitle=%q type="album"/>`, filedUnder)
			}
			_, _ = w.Write([]byte("<MediaContainer>" + body + "</MediaContainer>"))
		}))
		if key, err := client.ResolveAlbumForFile(ourFile, "/music", names, "Album", "Song"); err != nil || key != "/library/metadata/10" {
			t.Errorf("filed under %q: resolved (%q, %v)", filedUnder, key, err)
		}
	}
}
