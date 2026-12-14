package modules

import (
	"encoding/json"
	"strconv"

	"github.com/aunefyren/autotaggerr/models"
)

// NamingSample is a release the profile editor previews templates against, and that
// validation renders them against. Built in rather than fetched: a preview should not
// cost a rate-limited request per keystroke, and validation must not depend on what
// the cache happens to hold. The IDs are placeholders, not MusicBrainz's.
type NamingSample struct {
	Label   string                            `json:"label"`
	Release models.MusicBrainzReleaseResponse `json:"-"`
	TrackID string                            `json:"-"`
	// File is the sample's file: one lossless with a release group, one lossy without
	// either, so a template is seen with its file tokens both filled and empty.
	File NamingFile `json:"-"`
}

// sampleFLAC and sampleMP3 are the two kinds of file the samples are, as a naming
// template reads them.
var (
	sampleFLAC = NamingFile{Ext: ".flac", Audio: AudioProperties{Codec: "FLAC", BitsPerSample: 24}, ReleaseGroup: "GRP"}
	sampleMP3  = NamingFile{Ext: ".mp3", Audio: AudioProperties{Codec: "MP3"}}
)

func sampleArtist(id, name, sortName string) []models.ArtistCredit {
	return []models.ArtistCredit{{Name: name, Artist: models.Artist{ID: id, Name: name, SortName: sortName}}}
}

func sampleTrack(id string, position int, title string, credit []models.ArtistCredit) models.Track {
	t := models.Track{ID: id, Position: position, Number: strconv.Itoa(position), Title: title, ArtistCredit: credit}
	t.Recording.Title = title
	return t
}

func sampleRelease(id, groupID, title, date string, credit []models.ArtistCredit, media ...models.MusicBrainzMedia) models.MusicBrainzReleaseResponse {
	return models.MusicBrainzReleaseResponse{
		ID:           id,
		Title:        title,
		Date:         date,
		ArtistCredit: credit,
		ReleaseGroup: models.ReleaseGroup{
			ID:               groupID,
			Title:            title,
			FirstReleaseDate: date,
			PrimaryType:      "Album",
			ArtistCredit:     credit,
		},
		Media: media,
	}
}

func sampleID(n string) string { return "00000000-0000-4000-8000-0000000000" + n }

var (
	sampleRumours = func() models.MusicBrainzReleaseResponse {
		fm := sampleArtist(sampleID("01"), "Fleetwood Mac", "Fleetwood Mac")
		return sampleRelease(sampleID("11"), sampleID("21"), "Rumours", "1977-02-04", fm,
			models.MusicBrainzMedia{Position: 1, Format: "CD", Tracks: []models.Track{
				sampleTrack(sampleID("31"), 1, "Second Hand News", fm),
				sampleTrack(sampleID("32"), 2, "Dreams", fm),
			}})
	}()

	sampleWhiteAlbum = func() models.MusicBrainzReleaseResponse {
		beatles := sampleArtist(sampleID("02"), "The Beatles", "Beatles, The")
		return sampleRelease(sampleID("12"), sampleID("22"), "The Beatles", "1968-11-22", beatles,
			models.MusicBrainzMedia{Position: 1, Format: "CD", Tracks: []models.Track{
				sampleTrack(sampleID("41"), 1, "Back in the U.S.S.R.", beatles),
			}},
			models.MusicBrainzMedia{Position: 2, Format: "CD", Tracks: []models.Track{
				sampleTrack(sampleID("51"), 1, "Birthday", beatles),
				sampleTrack(sampleID("52"), 2, "Yer Blues", beatles),
				sampleTrack(sampleID("53"), 3, "Mother Nature's Son", beatles),
				sampleTrack(sampleID("54"), 4, "Everybody's Got Something to Hide Except Me and My Monkey", beatles),
				sampleTrack(sampleID("55"), 5, "Sexy Sadie", beatles),
			}})
	}()

	sampleBackInBlack = func() models.MusicBrainzReleaseResponse {
		acdc := sampleArtist(sampleID("03"), "AC/DC", "AC/DC")
		return sampleRelease(sampleID("13"), sampleID("23"), "Back in Black", "1980-07-25", acdc,
			models.MusicBrainzMedia{Position: 1, Format: "CD", Tracks: []models.Track{
				sampleTrack(sampleID("61"), 1, "Hells Bells", acdc),
			}})
	}()

	sampleJustice = func() models.MusicBrainzReleaseResponse {
		metallica := sampleArtist(sampleID("04"), "Metallica", "Metallica")
		return sampleRelease(sampleID("14"), sampleID("24"), "...And Justice for All", "1988-08-25", metallica,
			models.MusicBrainzMedia{Position: 1, Format: "CD", Tracks: []models.Track{
				sampleTrack(sampleID("71"), 1, "Blackened", metallica),
				sampleTrack(sampleID("72"), 2, "...And Justice for All", metallica),
			}})
	}()
)

// NamingSamples is what the profile editor shows a template rendering: a plain album,
// a disc of a multi-disc one, and the two kinds of name that cleaning exists for.
func NamingSamples() []NamingSample {
	return []NamingSample{
		{Label: "a single-disc album", Release: sampleRumours, TrackID: sampleID("32"), File: sampleFLAC},
		{Label: "a disc of a multi-disc album", Release: sampleWhiteAlbum, TrackID: sampleID("51"), File: sampleFLAC},
		{Label: "a name with a slash", Release: sampleBackInBlack, TrackID: sampleID("61"), File: sampleMP3},
		{Label: "a name with leading dots", Release: sampleJustice, TrackID: sampleID("72"), File: sampleFLAC},
	}
}

// namingDiscProbe is disc 2, track 5: the numbers validation reads back, chosen so
// that neither can be right by accident.
func namingDiscProbe() NamingSample {
	return NamingSample{Label: "disc 2, track 5", Release: sampleWhiteAlbum, TrackID: sampleID("55"), File: sampleFLAC}
}

// namingConflictPair is what a conflict template is checked against: First, an Unlike
// release that differs from it in everything the level's tokens read, and a Twin that
// differs from it only in MBID.
type namingConflictPair struct {
	First, Unlike, Twin NamingSample
}

// namingConflictProbe is the pair for a conflict template: same-named artists for the
// artist folder, editions of one album for the album folder.
func namingConflictProbe(field NamingField) namingConflictPair {
	if field.base() == NamingArtistFolder {
		return namingConflictPair{
			First:  sampleNamesake(sampleID("05"), "", sampleID("15"), sampleID("81")),
			Unlike: sampleNamesake(sampleID("06"), "1960s band", sampleID("16"), sampleID("82")),
			Twin:   sampleNamesake(sampleID("07"), "", sampleID("17"), sampleID("83")),
		}
	}
	edition := func(id, trackID, date, country, format, catalog, comment string) NamingSample {
		r := sampleRumours
		r.ID, r.Date, r.Country, r.Disambiguation = id, date, country, comment
		r.Media = []models.MusicBrainzMedia{{Position: 1, Format: format, Tracks: []models.Track{
			sampleTrack(trackID, 1, "Second Hand News", r.ArtistCredit),
		}}}
		// LabelInfo is an anonymous struct, so the one field is set the way MusicBrainz
		// would set it.
		r.LabelInfo = nil
		_ = json.Unmarshal([]byte(`[{"catalog-number":`+strconv.Quote(catalog)+`}]`), &r.LabelInfo)
		return NamingSample{Label: "an edition of " + r.Title, Release: r, TrackID: trackID, File: sampleFLAC}
	}
	return namingConflictPair{
		First:  edition(sampleID("91"), sampleID("94"), "1977-02-04", "GB", "Vinyl", "K 56344", ""),
		Unlike: edition(sampleID("92"), sampleID("95"), "2004-03-22", "US", "CD", "R2 73001", "remaster"),
		Twin:   edition(sampleID("93"), sampleID("96"), "1977-02-04", "GB", "Vinyl", "K 56344", ""),
	}
}

// sampleNamesake is an album by an artist named Nirvana: one of several real artists
// of that name, told apart by MusicBrainz's comment where there is one.
func sampleNamesake(artistID, comment, releaseID, trackID string) NamingSample {
	credit := []models.ArtistCredit{{Name: "Nirvana", Artist: models.Artist{ID: artistID, Name: "Nirvana", SortName: "Nirvana", Disambiguation: comment}}}
	r := sampleRelease(releaseID, releaseID, "Nevermind", "1991-09-24", credit,
		models.MusicBrainzMedia{Position: 1, Format: "CD", Tracks: []models.Track{sampleTrack(trackID, 1, "Breed", credit)}})
	return NamingSample{Label: "an album by an artist named Nirvana", Release: r, TrackID: trackID, File: sampleFLAC}
}

// NamingEverythingTaken is an occupancy in which every folder is someone else's, so
// each level with a conflict template renders it.
var NamingEverythingTaken NamingOccupancy = namingAllTaken{}

// namingLevelTaken takes the folders of one level only.
type namingLevelTaken struct{ artist, album bool }

func (n namingLevelTaken) ArtistFolderTaken(string, string) bool        { return n.artist }
func (n namingLevelTaken) AlbumFolderTaken(string, string, string) bool { return n.album }

// NamingConflictSample is a sample with the occupancy it is previewed in: the folder of
// its own level taken, the other free.
type NamingConflictSample struct {
	NamingSample
	Taken NamingOccupancy `json:"-"`
}

// NamingConflictSamples are what the profile editor previews the conflict templates
// against: an edition arriving where another edition of its album is, and an album of
// an artist arriving where a same-named artist is.
func NamingConflictSamples() []NamingConflictSample {
	album := namingConflictProbe(NamingAlbumFolderConflict).Unlike
	album.Label = "a second edition of an album"
	artist := namingConflictProbe(NamingArtistFolderConflict).Unlike
	artist.Label = "a second artist of the same name"
	return []NamingConflictSample{
		{NamingSample: album, Taken: namingLevelTaken{album: true}},
		{NamingSample: artist, Taken: namingLevelTaken{artist: true}},
	}
}
