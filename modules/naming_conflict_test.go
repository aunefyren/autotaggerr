package modules

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/aunefyren/autotaggerr/models"
)

// A doubled brace is a literal one, read left to right before any token, as in Lidarr:
// "{{Edition MbId}}" is the text, "{{{Edition MbId}}}" the ID in braces.
func TestNamingLiteralBraces(t *testing.T) {
	rumours := NamingSamples()[0]
	cases := []struct{ album, want string }{
		{"{Album Title} {{{Edition MbId}}}", "Rumours {" + sampleID("11") + "}"},
		{"{Album Title} {{Edition MbId}}", "Rumours {Edition MbId}"},
		{"{{{Album Title}}}", "{Rumours}"},
		{"{Album Title} {{x", "Rumours {x"},
		{"{Album Title} x}}", "Rumours x}"},
	}
	for _, c := range cases {
		if check := ValidateNamingTemplates(models.NamingTemplates{AlbumFolder: c.album}); !check.OK() {
			t.Errorf("%q rejected: %v", c.album, check.Errors)
			continue
		}
		path, err := RenderLibraryPath(models.NamingTemplates{AlbumFolder: c.album}, rumours.Release, rumours.TrackID, rumours.File)
		if err != nil {
			t.Fatalf("%q: %v", c.album, err)
		}
		if path.Album != c.want {
			t.Errorf("%q rendered %q, want %q", c.album, path.Album, c.want)
		}
	}
	for _, bad := range []string{"{Album Title} {x", "{Album Title} x}", "{Album Title}}"} {
		if check := ValidateNamingTemplates(models.NamingTemplates{AlbumFolder: bad}); check.OK() {
			t.Errorf("%q accepted, want an unbalanced brace refused", bad)
		}
	}
}

// fakeOccupancy holds folders by name for named identities.
type fakeOccupancy struct {
	artists map[string]string // artist folder → artist MBID holding it
	albums  map[string]string // "artist/album" → release MBID holding it
}

func (f fakeOccupancy) ArtistFolderTaken(folder, id string) bool {
	holder, ok := f.artists[folder]
	return ok && holder != id
}

func (f fakeOccupancy) AlbumFolderTaken(artist, album, id string) bool {
	holder, ok := f.albums[artist+"/"+album]
	return ok && holder != id
}

// A conflict template is used only where another identity holds the primary folder,
// the artist folder is settled before the album folder is asked about, and a level
// without one keeps its primary name whoever holds it.
func TestRenderLibraryPathInUsesConflictTemplates(t *testing.T) {
	rumours := NamingSamples()[0]
	templates := models.NamingTemplates{
		ArtistFolderConflict: "{Artist Name} [{Artist MbId}]",
		AlbumFolderConflict:  "{Album Title} ({Release Year}) [{Edition MbId}]",
	}
	render := func(occ NamingOccupancy) LibraryPath {
		t.Helper()
		path, err := RenderLibraryPathIn(templates, rumours.Release, rumours.TrackID, rumours.File, occ)
		if err != nil {
			t.Fatal(err)
		}
		return path
	}

	if got := render(fakeOccupancy{}); filepath.ToSlash(got.Rel()) != "Fleetwood Mac/Rumours (1977)/02 Dreams.flac" || got.AlbumTaken != "" || got.ArtistTaken != "" {
		t.Errorf("free folders: %+v", got)
	}
	own := fakeOccupancy{artists: map[string]string{"Fleetwood Mac": sampleID("01")}, albums: map[string]string{"Fleetwood Mac/Rumours (1977)": sampleID("11")}}
	if got := render(own); got.Album != "Rumours (1977)" || got.Artist != "Fleetwood Mac" {
		t.Errorf("held by itself: %+v", got)
	}
	edition := fakeOccupancy{albums: map[string]string{"Fleetwood Mac/Rumours (1977)": "another-edition"}}
	if got := render(edition); got.Album != "Rumours (1977) ["+sampleID("11")+"]" || got.AlbumTaken != "Rumours (1977)" {
		t.Errorf("held by another edition: %+v", got)
	}
	// The album folder is asked about inside the artist folder that was settled: the
	// plain album name under the conflict artist folder is free.
	namesake := fakeOccupancy{
		artists: map[string]string{"Fleetwood Mac": "another-artist"},
		albums:  map[string]string{"Fleetwood Mac/Rumours (1977)": "another-edition"},
	}
	if got := render(namesake); got.Artist != "Fleetwood Mac ["+sampleID("01")+"]" || got.Album != "Rumours (1977)" || got.ArtistTaken != "Fleetwood Mac" {
		t.Errorf("held by a namesake: %+v", got)
	}
	// Without conflict templates nothing changes, taken or not: the caller reports it.
	if path, _ := RenderLibraryPathIn(models.NamingTemplates{}, rumours.Release, rumours.TrackID, rumours.File, edition); path.Album != "Rumours (1977)" || path.AlbumTaken != "" {
		t.Errorf("no conflict template: %+v", path)
	}
	// A conflict template whose telling token is empty renders the taken name again,
	// and is not reported as a way out.
	templates.AlbumFolderConflict = "{Album Title} ({Release Year}){ [Edition Disambiguation]}"
	if got := render(edition); got.Album != "Rumours (1977)" || got.AlbumTaken != "" {
		t.Errorf("empty telling token: %+v", got)
	}
}

// A conflict template that cannot tell two editions (or two namesakes) apart is
// refused; one that tells them apart only by fields real pairs can share, or only by a
// token that can be empty, is accepted with a warning; one using the MBID is clean.
func TestValidateConflictTemplates(t *testing.T) {
	cases := []struct {
		name      string
		templates models.NamingTemplates
		field     NamingField
		err, warn string
	}{
		{"album: no edition token", models.NamingTemplates{AlbumFolderConflict: "{Album Title} - copy"}, NamingAlbumFolderConflict, "cannot give the second", ""},
		{"album: year only", models.NamingTemplates{AlbumFolderConflict: "{Album Title} [{Edition Year}]"}, NamingAlbumFolderConflict, "", "only {Edition MbId}"},
		{"album: comment only", models.NamingTemplates{AlbumFolderConflict: "{Album Title} ({Release Year}){ [Edition Disambiguation]}"}, NamingAlbumFolderConflict, "", "leaves the collision"},
		{"album: MBID", models.NamingTemplates{AlbumFolderConflict: "{Album Title} ({Release Year}) {{{Edition MbId}}}"}, NamingAlbumFolderConflict, "", ""},
		{"album: a track token", models.NamingTemplates{AlbumFolderConflict: "{Album Title} {track}"}, NamingAlbumFolderConflict, "belongs to the track file", ""},
		{"artist: an album token", models.NamingTemplates{ArtistFolderConflict: "{Artist Name} {Album Title}"}, NamingArtistFolderConflict, "belongs to the album folder", ""},
		{"artist: no artist token", models.NamingTemplates{ArtistFolderConflict: "{Artist Name} 2"}, NamingArtistFolderConflict, "cannot give the second", ""},
		{"artist: comment only", models.NamingTemplates{ArtistFolderConflict: "{Artist Name}{ (Artist Disambiguation)}"}, NamingArtistFolderConflict, "", "only {Artist MbId}"},
		{"artist: MBID", models.NamingTemplates{ArtistFolderConflict: "{Artist Name} [{Artist MbId}]"}, NamingArtistFolderConflict, "", ""},
		{"none set", models.NamingTemplates{}, NamingAlbumFolderConflict, "", ""},
	}
	for _, c := range cases {
		check := ValidateNamingTemplates(c.templates)
		gotErr, gotWarn := check.Errors[c.field], check.Warnings[c.field]
		if c.err == "" && gotErr != "" || c.err != "" && !strings.Contains(gotErr, c.err) {
			t.Errorf("%s: error %q, want %q", c.name, gotErr, c.err)
		}
		if c.warn == "" && gotWarn != "" || c.warn != "" && !strings.Contains(gotWarn, c.warn) {
			t.Errorf("%s: warning %q, want %q", c.name, gotWarn, c.warn)
		}
	}
}

// The editor's conflict previews render each conflict template with only its own
// level taken, so the edition preview does not show an artist conflict too.
func TestNamingConflictSamplesRenderTheConflictTemplates(t *testing.T) {
	templates := models.NamingTemplates{ArtistFolderConflict: "{Artist Name} [{Artist MbId}]", AlbumFolderConflict: "{Album Title} [{Edition Year}]"}
	samples := NamingConflictSamples()
	album, err := RenderLibraryPathIn(templates, samples[0].Release, samples[0].TrackID, samples[0].File, samples[0].Taken)
	if err != nil || album.Album != "Rumours [2004]" || album.Artist != "Fleetwood Mac" {
		t.Errorf("album sample: %+v, %v", album, err)
	}
	artist, err := RenderLibraryPathIn(templates, samples[1].Release, samples[1].TrackID, samples[1].File, samples[1].Taken)
	if err != nil || artist.Artist != "Nirvana ["+sampleID("06")+"]" || artist.Album != "Nevermind (1991)" {
		t.Errorf("artist sample: %+v, %v", artist, err)
	}
}
