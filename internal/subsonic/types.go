package subsonic

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"regexp"
	"strings"
	"time"

	"razhintify/internal/domain"
	"razhintify/internal/library"
)

const apiVersion = "1.16.1"

// ResponseEnvelope wraps JSON responses under the top-level "subsonic-response" key.
type ResponseEnvelope struct {
	SubsonicResponse SubsonicResponse `json:"subsonic-response"`
}

// SubsonicResponse represents the standard Subsonic API response payload (JSON + XML).
type SubsonicResponse struct {
	XMLName       xml.Name           `json:"-" xml:"http://subsonic.org/restapi subsonic-response"`
	Status        string             `json:"status" xml:"status,attr"`
	Version       string             `json:"version" xml:"version,attr"`
	Type          string             `json:"type,omitempty" xml:"type,attr,omitempty"`
	ServerVersion string             `json:"serverVersion,omitempty" xml:"serverVersion,attr,omitempty"`
	OpenSubsonic  bool               `json:"openSubsonic,omitempty" xml:"openSubsonic,attr,omitempty"`
	Error         *SubsonicError     `json:"error,omitempty" xml:"error,omitempty"`
	License       *License           `json:"license,omitempty" xml:"license,omitempty"`
	User          *User              `json:"user,omitempty" xml:"user,omitempty"`
	MusicFolders  *MusicFolders      `json:"musicFolders,omitempty" xml:"musicFolders,omitempty"`
	Indexes       *Indexes           `json:"indexes,omitempty" xml:"indexes,omitempty"`
	Directory     *Directory         `json:"directory,omitempty" xml:"directory,omitempty"`
	Artists       *ArtistsID3        `json:"artists,omitempty" xml:"artists,omitempty"`
	Artist        *ArtistWithAlbums  `json:"artist,omitempty" xml:"artist,omitempty"`
	Album         *AlbumWithSongsID3 `json:"album,omitempty" xml:"album,omitempty"`
	AlbumList     *AlbumList         `json:"albumList,omitempty" xml:"albumList,omitempty"`
	AlbumList2    *AlbumList2        `json:"albumList2,omitempty" xml:"albumList2,omitempty"`
	Song          *ChildSong              `json:"song,omitempty" xml:"song,omitempty"`
	SearchResult3 *SearchResult3          `json:"searchResult3,omitempty" xml:"searchResult3,omitempty"`
	Starred       *Starred                `json:"starred,omitempty" xml:"starred,omitempty"`
	Starred2      *Starred2               `json:"starred2,omitempty" xml:"starred2,omitempty"`
	Playlists     *Playlists              `json:"playlists,omitempty" xml:"playlists,omitempty"`
	Playlist      *PlaylistWithSongs      `json:"playlist,omitempty" xml:"playlist,omitempty"`
	OpenSubsonicExtensions []OpenSubsonicExtension `json:"openSubsonicExtensions,omitempty" xml:"openSubsonicExtensions,omitempty"`
}

// OpenSubsonicExtension describes a supported OpenSubsonic extension.
type OpenSubsonicExtension struct {
	Name     string `json:"name" xml:"name,attr"`
	Versions []int  `json:"versions" xml:"versions"`
}

// ArtistRef is an OpenSubsonic reference to a single artist entity.
type ArtistRef struct {
	ID   string `json:"id" xml:"id,attr"`
	Name string `json:"name" xml:"name,attr"`
}

type SubsonicError struct {
	Code    int    `json:"code" xml:"code,attr"`
	Message string `json:"message" xml:"message,attr"`
}

type License struct {
	Valid bool `json:"valid" xml:"valid,attr"`
}

type User struct {
	Username            string `json:"username" xml:"username,attr"`
	ScrobblingEnabled   bool   `json:"scrobblingEnabled" xml:"scrobblingEnabled,attr"`
	AdminRole           bool   `json:"adminRole" xml:"adminRole,attr"`
	SettingsRole        bool   `json:"settingsRole" xml:"settingsRole,attr"`
	DownloadRole        bool   `json:"downloadRole" xml:"downloadRole,attr"`
	UploadRole          bool   `json:"uploadRole" xml:"uploadRole,attr"`
	PlaylistRole        bool   `json:"playlistRole" xml:"playlistRole,attr"`
	CoverArtRole        bool   `json:"coverArtRole" xml:"coverArtRole,attr"`
	CommentRole         bool   `json:"commentRole" xml:"commentRole,attr"`
	PodcastRole         bool   `json:"podcastRole" xml:"podcastRole,attr"`
	StreamRole          bool   `json:"streamRole" xml:"streamRole,attr"`
	JukeboxRole         bool   `json:"jukeboxRole" xml:"jukeboxRole,attr"`
	ShareRole           bool   `json:"shareRole" xml:"shareRole,attr"`
	VideoConversionRole bool   `json:"videoConversionRole" xml:"videoConversionRole,attr"`
	Folder              []int  `json:"folder" xml:"folder"`
}

type MusicFolders struct {
	MusicFolder []MusicFolder `json:"musicFolder" xml:"musicFolder"`
}

type MusicFolder struct {
	ID   int    `json:"id" xml:"id,attr"`
	Name string `json:"name" xml:"name,attr"`
}

type Indexes struct {
	LastModified    int64   `json:"lastModified" xml:"lastModified,attr"`
	IgnoredArticles string  `json:"ignoredArticles" xml:"ignoredArticles,attr"`
	Index           []Index `json:"index" xml:"index"`
}

type Index struct {
	Name   string        `json:"name" xml:"name,attr"`
	Artist []IndexArtist `json:"artist" xml:"artist"`
}

type IndexArtist struct {
	ID         string `json:"id" xml:"id,attr"`
	Name       string `json:"name" xml:"name,attr"`
	AlbumCount int    `json:"albumCount,omitempty" xml:"albumCount,attr,omitempty"`
}

type Directory struct {
	ID    string      `json:"id" xml:"id,attr"`
	Name  string      `json:"name" xml:"name,attr"`
	Child []ChildSong `json:"child" xml:"child"`
}

type ArtistsID3 struct {
	IgnoredArticles string     `json:"ignoredArticles" xml:"ignoredArticles,attr"`
	Index           []IndexID3 `json:"index" xml:"index"`
}

type IndexID3 struct {
	Name   string      `json:"name" xml:"name,attr"`
	Artist []ArtistID3 `json:"artist" xml:"artist"`
}

type ArtistID3 struct {
	ID         string `json:"id" xml:"id,attr"`
	Name       string `json:"name" xml:"name,attr"`
	CoverArt   string `json:"coverArt,omitempty" xml:"coverArt,attr,omitempty"`
	AlbumCount int    `json:"albumCount" xml:"albumCount,attr"`
}

type ArtistWithAlbums struct {
	ID         string     `json:"id" xml:"id,attr"`
	Name       string     `json:"name" xml:"name,attr"`
	CoverArt   string     `json:"coverArt,omitempty" xml:"coverArt,attr,omitempty"`
	AlbumCount int        `json:"albumCount" xml:"albumCount,attr"`
	Album      []AlbumID3 `json:"album" xml:"album"`
}

type AlbumID3 struct {
	ID            string      `json:"id" xml:"id,attr"`
	Name          string      `json:"name" xml:"name,attr"`
	Artist        string      `json:"artist,omitempty" xml:"artist,attr,omitempty"`
	ArtistID      string      `json:"artistId,omitempty" xml:"artistId,attr,omitempty"`
	Artists       []ArtistRef `json:"artists,omitempty" xml:"artists>artist,omitempty"`
	DisplayArtist string      `json:"displayArtist,omitempty" xml:"displayArtist,attr,omitempty"`
	CoverArt      string      `json:"coverArt,omitempty" xml:"coverArt,attr,omitempty"`
	SongCount     int         `json:"songCount" xml:"songCount,attr"`
	Duration      int         `json:"duration" xml:"duration,attr"`
	Created       string      `json:"created" xml:"created,attr"`
	Starred       string      `json:"starred,omitempty" xml:"starred,attr,omitempty"`
}

type AlbumWithSongsID3 struct {
	ID            string      `json:"id" xml:"id,attr"`
	Name          string      `json:"name" xml:"name,attr"`
	Artist        string      `json:"artist,omitempty" xml:"artist,attr,omitempty"`
	ArtistID      string      `json:"artistId,omitempty" xml:"artistId,attr,omitempty"`
	Artists       []ArtistRef `json:"artists,omitempty" xml:"artists>artist,omitempty"`
	DisplayArtist string      `json:"displayArtist,omitempty" xml:"displayArtist,attr,omitempty"`
	CoverArt      string      `json:"coverArt,omitempty" xml:"coverArt,attr,omitempty"`
	SongCount     int         `json:"songCount" xml:"songCount,attr"`
	Duration      int         `json:"duration" xml:"duration,attr"`
	Created       string      `json:"created" xml:"created,attr"`
	Starred       string      `json:"starred,omitempty" xml:"starred,attr,omitempty"`
	Song          []ChildSong `json:"song" xml:"song"`
}

type AlbumList struct {
	Album []ChildSong `json:"album" xml:"album"`
}

type AlbumList2 struct {
	Album []AlbumID3 `json:"album" xml:"album"`
}

type ChildSong struct {
	ID          string `json:"id" xml:"id,attr"`
	Parent      string `json:"parent,omitempty" xml:"parent,attr,omitempty"`
	IsDir       bool   `json:"isDir" xml:"isDir,attr"`
	Title       string `json:"title" xml:"title,attr"`
	Album       string `json:"album,omitempty" xml:"album,attr,omitempty"`
	Artist      string `json:"artist,omitempty" xml:"artist,attr,omitempty"`
	Genre       string `json:"genre,omitempty" xml:"genre,attr,omitempty"`
	Year        int    `json:"year,omitempty" xml:"year,attr,omitempty"`
	Track       int    `json:"track,omitempty" xml:"track,attr,omitempty"`
	CoverArt    string `json:"coverArt,omitempty" xml:"coverArt,attr,omitempty"`
	Size        int64  `json:"size,omitempty" xml:"size,attr,omitempty"`
	ContentType string `json:"contentType,omitempty" xml:"contentType,attr,omitempty"`
	Suffix      string `json:"suffix,omitempty" xml:"suffix,attr,omitempty"`
	Duration    int    `json:"duration,omitempty" xml:"duration,attr,omitempty"`
	BitRate     int    `json:"bitRate,omitempty" xml:"bitRate,attr,omitempty"`
	Path        string `json:"path,omitempty" xml:"path,attr,omitempty"`
	IsVideo     bool   `json:"isVideo" xml:"isVideo,attr"`
	Created     string `json:"created" xml:"created,attr"`
	AlbumID            string      `json:"albumId,omitempty" xml:"albumId,attr,omitempty"`
	ArtistID           string      `json:"artistId,omitempty" xml:"artistId,attr,omitempty"`
	Artists            []ArtistRef `json:"artists,omitempty" xml:"artists>artist,omitempty"`
	DisplayArtist      string      `json:"displayArtist,omitempty" xml:"displayArtist,attr,omitempty"`
	AlbumArtists       []ArtistRef `json:"albumArtists,omitempty" xml:"albumArtists>artist,omitempty"`
	DisplayAlbumArtist string      `json:"displayAlbumArtist,omitempty" xml:"displayAlbumArtist,attr,omitempty"`
	Type               string      `json:"type,omitempty" xml:"type,attr,omitempty"`
	SongCount          int         `json:"songCount,omitempty" xml:"songCount,attr,omitempty"`
	Starred            string      `json:"starred,omitempty" xml:"starred,attr,omitempty"`
}

type SearchResult3 struct {
	Artist []ArtistID3 `json:"artist" xml:"artist"`
	Album  []AlbumID3  `json:"album" xml:"album"`
	Song   []ChildSong `json:"song" xml:"song"`
}

type Starred struct {
	Artist []IndexArtist `json:"artist" xml:"artist"`
	Album  []ChildSong   `json:"album" xml:"album"`
	Song   []ChildSong   `json:"song" xml:"song"`
}

type Starred2 struct {
	Artist []ArtistID3 `json:"artist" xml:"artist"`
	Album  []AlbumID3  `json:"album" xml:"album"`
	Song   []ChildSong `json:"song" xml:"song"`
}

type Playlists struct {
	Playlist []PlaylistSummary `json:"playlist" xml:"playlist"`
}

type PlaylistSummary struct {
	ID        string `json:"id" xml:"id,attr"`
	Name      string `json:"name" xml:"name,attr"`
	Comment   string `json:"comment,omitempty" xml:"comment,attr,omitempty"`
	Owner     string `json:"owner" xml:"owner,attr"`
	Public    bool   `json:"public" xml:"public,attr"`
	SongCount int    `json:"songCount" xml:"songCount,attr"`
	Duration  int    `json:"duration" xml:"duration,attr"`
	Created   string `json:"created" xml:"created,attr"`
	Changed   string `json:"changed" xml:"changed,attr"`
	CoverArt  string `json:"coverArt,omitempty" xml:"coverArt,attr,omitempty"`
}

type PlaylistWithSongs struct {
	ID        string      `json:"id" xml:"id,attr"`
	Name      string      `json:"name" xml:"name,attr"`
	Comment   string      `json:"comment,omitempty" xml:"comment,attr,omitempty"`
	Owner     string      `json:"owner" xml:"owner,attr"`
	Public    bool        `json:"public" xml:"public,attr"`
	SongCount int         `json:"songCount" xml:"songCount,attr"`
	Duration  int         `json:"duration" xml:"duration,attr"`
	Created   string      `json:"created" xml:"created,attr"`
	Changed   string      `json:"changed" xml:"changed,attr"`
	CoverArt  string      `json:"coverArt,omitempty" xml:"coverArt,attr,omitempty"`
	Entry     []ChildSong `json:"entry" xml:"entry"`
}

func makeArtistID(artist string) string {
	return library.MakeArtistID(artist)
}

// MakeAlbumID returns the canonical Subsonic album ID for an artist and album title.
func MakeAlbumID(artist, album string) string {
	return library.MakeAlbumID(artist, album)
}

func makeAlbumID(artist, album string) string {
	return library.MakeAlbumID(artist, album)
}

func makeCandidateID(cand domain.AudioCandidate) string {
	key := strings.ToLower(strings.TrimSpace(string(cand.Provider))) + "::" +
		strings.ToLower(strings.TrimSpace(cand.Artist)) + "::" +
		strings.ToLower(strings.TrimSpace(cand.Title)) + "::" +
		strings.TrimSpace(cand.WebpageURL) + "::" +
		strings.TrimSpace(cand.DownloadURL)
	sum := sha256.Sum256([]byte(key))
	return "src_" + hex.EncodeToString(sum[:8])
}

func formatSubsonicTime(t time.Time) string {
	if t.IsZero() {
		return time.Now().UTC().Format(time.RFC3339)
	}
	return t.UTC().Format(time.RFC3339)
}

var featSuffixRe = regexp.MustCompile(`(?i)\s*(?:[\(\[]\s*(?:feat\.?|ft\.?|featuring)\b[^\)\]]*[\)\]]|\b(?:feat\.?|ft\.?|featuring)\b.*)$`)
var artistSepRe = regexp.MustCompile(`\s*,\s+|\s*;\s*|\s*/\s*|\s+&\s+`)

func stripFeatSuffix(artist string) string {
	cleaned := strings.TrimSpace(featSuffixRe.ReplaceAllString(strings.TrimSpace(artist), ""))
	if cleaned == "" {
		return strings.TrimSpace(artist)
	}
	return cleaned
}

// artistPrefixes returns candidate primary-artist prefixes from shortest to longest
// (excluding the full string itself) split on ", ", ";", "/", or " & ".
func artistPrefixes(cleaned string) []string {
	locs := artistSepRe.FindAllStringIndex(cleaned, -1)
	if len(locs) == 0 {
		return nil
	}
	out := make([]string, 0, len(locs))
	for _, loc := range locs {
		if p := strings.TrimSpace(cleaned[:loc[0]]); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// allArtistTokens splits cleaned artist string on ", ", ";", "/", or " & ".
func allArtistTokens(cleaned string) []string {
	parts := artistSepRe.Split(cleaned, -1)
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return out
}

// resolveAlbumArtists infers the canonical album/primary artist for each track
// so featured artists (e.g. "Gorillaz, Neneh Cherry", "Gorillaz feat. X",
// or "Джигли, Слава КПСС" in a Слава КПСС album) group into the same album
// without losing the full track-level artist display string.
func resolveAlbumArtists(tracks []domain.Track) map[string]string {
	knownArtists := make(map[string]string, len(tracks))
	for _, t := range tracks {
		cleaned := stripFeatSuffix(t.Artist)
		if cleaned == "" {
			continue
		}
		key := strings.ToLower(cleaned)
		if _, exists := knownArtists[key]; !exists {
			knownArtists[key] = cleaned
		}
	}

	// Count solo and total appearances per artist within each album so tracks where a
	// guest appears first (e.g. "Джигли, Слава КПСС") still attach to the album owner.
	type albumStats struct {
		total      int
		soloCounts map[string]int
		tokCounts  map[string]int
		canon      map[string]string
	}
	byAlbum := make(map[string]*albumStats)
	for _, t := range tracks {
		albKey := strings.ToLower(strings.TrimSpace(t.Album))
		if albKey == "" {
			continue
		}
		st := byAlbum[albKey]
		if st == nil {
			st = &albumStats{
				soloCounts: make(map[string]int),
				tokCounts:  make(map[string]int),
				canon:      make(map[string]string),
			}
			byAlbum[albKey] = st
		}
		st.total++
		cleaned := stripFeatSuffix(t.Artist)
		if cleaned == "" {
			continue
		}
		toks := allArtistTokens(cleaned)
		if len(toks) == 1 {
			k := strings.ToLower(toks[0])
			st.soloCounts[k]++
			if _, ok := st.canon[k]; !ok {
				st.canon[k] = toks[0]
			}
		}
		seenTok := make(map[string]struct{}, len(toks))
		for _, tok := range toks {
			k := strings.ToLower(tok)
			if _, dup := seenTok[k]; dup {
				continue
			}
			seenTok[k] = struct{}{}
			st.tokCounts[k]++
			if _, ok := st.canon[k]; !ok {
				st.canon[k] = tok
			}
		}
	}

	dominantAlbumArtist := make(map[string]string, len(byAlbum))
	for albKey, st := range byAlbum {
		if st.total < 2 {
			continue
		}
		bestKey := ""
		bestScore := 0
		for k, cnt := range st.tokCounts {
			if cnt*2 <= st.total {
				continue // must appear in strictly more than half of the album's tracks
			}
			if _, known := knownArtists[k]; !known {
				continue // avoid splitting artists like "Tyler, The Creator" when "Tyler" is not a known artist
			}
			score := cnt*1000 + st.soloCounts[k]
			if score > bestScore {
				bestScore = score
				bestKey = k
			}
		}
		if bestKey != "" {
			dominantAlbumArtist[albKey] = st.canon[bestKey]
		}
	}

	result := make(map[string]string, len(tracks))
	unmatched := make([]domain.Track, 0)
	albumFirstSegCounts := make(map[string]map[string]int)
	albumFirstSegCanon := make(map[string]map[string]string)

	for _, t := range tracks {
		if aa := strings.TrimSpace(t.AlbumArtist); aa != "" {
			result[t.ID] = aa
			continue
		}
		cleaned := stripFeatSuffix(t.Artist)
		if cleaned == "" {
			result[t.ID] = "Unknown Artist"
			continue
		}

		albKey := strings.ToLower(strings.TrimSpace(t.Album))
		if dom, ok := dominantAlbumArtist[albKey]; ok {
			domKey := strings.ToLower(dom)
			for _, tok := range allArtistTokens(cleaned) {
				if strings.ToLower(tok) == domKey {
					result[t.ID] = dom
					break
				}
			}
			if result[t.ID] != "" {
				continue
			}
		}

		if prefixes := artistPrefixes(cleaned); len(prefixes) > 0 {
			matched := false
			for _, prefix := range prefixes {
				if canon, ok := knownArtists[strings.ToLower(prefix)]; ok {
					result[t.ID] = canon
					matched = true
					break
				}
			}
			if matched {
				continue
			}

			albKey := strings.ToLower(strings.TrimSpace(t.Album))
			if albKey != "" {
				first := prefixes[0]
				firstKey := strings.ToLower(first)
				if albumFirstSegCounts[albKey] == nil {
					albumFirstSegCounts[albKey] = make(map[string]int)
					albumFirstSegCanon[albKey] = make(map[string]string)
				}
				albumFirstSegCounts[albKey][firstKey]++
				if _, ok := albumFirstSegCanon[albKey][firstKey]; !ok {
					albumFirstSegCanon[albKey][firstKey] = first
				}
			}
			unmatched = append(unmatched, t)
			continue
		}

		result[t.ID] = cleaned
	}

	for _, t := range unmatched {
		cleaned := stripFeatSuffix(t.Artist)
		albKey := strings.ToLower(strings.TrimSpace(t.Album))
		if albKey != "" {
			if prefixes := artistPrefixes(cleaned); len(prefixes) > 0 {
				firstKey := strings.ToLower(prefixes[0])
				if albumFirstSegCounts[albKey][firstKey] >= 2 {
					result[t.ID] = albumFirstSegCanon[albKey][firstKey]
					continue
				}
			}
		}
		result[t.ID] = cleaned
	}
	return result
}

func trackToChildSong(t domain.Track) ChildSong {
	return trackToChildSongWithAlbumArtist(t, "")
}

func trackToChildSongWithAlbumArtist(t domain.Track, albumArtist string) ChildSong {
	artist := strings.TrimSpace(t.Artist)
	if artist == "" {
		artist = "Unknown Artist"
	}
	albArtist := strings.TrimSpace(albumArtist)
	if albArtist == "" {
		albArtist = stripFeatSuffix(artist)
		if albArtist == "" {
			albArtist = artist
		}
	}
	title := strings.TrimSpace(t.Title)
	if title == "" {
		title = t.ID
	}
	album := strings.TrimSpace(t.Album)
	artistID := makeArtistID(albArtist)
	albumID := makeAlbumID(albArtist, album)
	if albumID == "" {
		albumID = "alb_singles_" + strings.TrimPrefix(artistID, "art_")
		if album == "" {
			album = "Singles"
		}
	}

	ext := string(t.FileExt)
	if ext == "" {
		ext = "mp3"
	}
	mimeType := t.MimeType
	if mimeType == "" {
		mimeType = domain.FileExt(ext).MimeType()
	}

	bitRate := 0
	if t.DurationSec > 0 && t.FileSizeBytes > 0 {
		bitRate = int((t.FileSizeBytes * 8) / int64(t.DurationSec) / 1000)
	}

	song := ChildSong{
		ID:          t.ID,
		Parent:      albumID,
		IsDir:       false,
		Title:       title,
		Album:       album,
		Artist:      artist,
		Genre:       t.Genre,
		Year:        t.Year,
		Track:       t.TrackNumber,
		CoverArt:    t.ID,
		Size:        t.FileSizeBytes,
		ContentType: mimeType,
		Suffix:      ext,
		Duration:    t.DurationSec,
		BitRate:     bitRate,
		Path:        artist + "/" + album + "/" + title + "." + ext,
		IsVideo:     false,
		Created:     formatSubsonicTime(t.AddedAt),
		AlbumID:     albumID,
		ArtistID:    artistID,
		Type:        "music",
	}
	if t.IsStarred {
		ts := t.StarredAt
		if ts.IsZero() {
			ts = t.UpdatedAt
		}
		song.Starred = formatSubsonicTime(ts)
	}
	return song
}

func candidateToChildSong(srcID string, cand domain.AudioCandidate) ChildSong {
	artist := strings.TrimSpace(cand.Artist)
	if artist == "" {
		artist = "Unknown Artist"
	}
	title := strings.TrimSpace(cand.Title)
	if title == "" {
		title = srcID
	}
	album := strings.TrimSpace(cand.Album)
	if album == "" {
		album = string(cand.Provider)
	}

	return ChildSong{
		ID:          srcID,
		Parent:      srcID,
		IsDir:       false,
		Title:       title,
		Album:       album,
		Artist:      artist,
		CoverArt:    srcID,
		ContentType: "audio/mpeg",
		Suffix:      "mp3",
		Duration:    cand.DurationSec,
		IsVideo:     false,
		Created:     time.Now().UTC().Format(time.RFC3339),
		Type:        "music",
	}
}
