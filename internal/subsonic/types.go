package subsonic

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"strings"
	"time"

	"razhintify/internal/domain"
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
	Song          *ChildSong         `json:"song,omitempty" xml:"song,omitempty"`
	SearchResult3 *SearchResult3     `json:"searchResult3,omitempty" xml:"searchResult3,omitempty"`
	Starred       *Starred           `json:"starred,omitempty" xml:"starred,omitempty"`
	Starred2      *Starred2          `json:"starred2,omitempty" xml:"starred2,omitempty"`
	Playlists     *Playlists         `json:"playlists,omitempty" xml:"playlists,omitempty"`
	Playlist      *PlaylistWithSongs `json:"playlist,omitempty" xml:"playlist,omitempty"`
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
	ID        string `json:"id" xml:"id,attr"`
	Name      string `json:"name" xml:"name,attr"`
	Artist    string `json:"artist,omitempty" xml:"artist,attr,omitempty"`
	ArtistID  string `json:"artistId,omitempty" xml:"artistId,attr,omitempty"`
	CoverArt  string `json:"coverArt,omitempty" xml:"coverArt,attr,omitempty"`
	SongCount int    `json:"songCount" xml:"songCount,attr"`
	Duration  int    `json:"duration" xml:"duration,attr"`
	Created   string `json:"created" xml:"created,attr"`
}

type AlbumWithSongsID3 struct {
	ID        string      `json:"id" xml:"id,attr"`
	Name      string      `json:"name" xml:"name,attr"`
	Artist    string      `json:"artist,omitempty" xml:"artist,attr,omitempty"`
	ArtistID  string      `json:"artistId,omitempty" xml:"artistId,attr,omitempty"`
	CoverArt  string      `json:"coverArt,omitempty" xml:"coverArt,attr,omitempty"`
	SongCount int         `json:"songCount" xml:"songCount,attr"`
	Duration  int         `json:"duration" xml:"duration,attr"`
	Created   string      `json:"created" xml:"created,attr"`
	Song      []ChildSong `json:"song" xml:"song"`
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
	AlbumID     string `json:"albumId,omitempty" xml:"albumId,attr,omitempty"`
	ArtistID    string `json:"artistId,omitempty" xml:"artistId,attr,omitempty"`
	Type        string `json:"type,omitempty" xml:"type,attr,omitempty"`
	Starred     string `json:"starred,omitempty" xml:"starred,attr,omitempty"`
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
	norm := strings.ToLower(strings.TrimSpace(artist))
	if norm == "" {
		norm = "unknown artist"
	}
	sum := sha256.Sum256([]byte("artist::" + norm))
	return "art_" + hex.EncodeToString(sum[:8])
}

func makeAlbumID(artist, album string) string {
	normArtist := strings.ToLower(strings.TrimSpace(artist))
	normAlbum := strings.ToLower(strings.TrimSpace(album))
	if normAlbum == "" {
		return ""
	}
	sum := sha256.Sum256([]byte("album::" + normArtist + "::" + normAlbum))
	return "alb_" + hex.EncodeToString(sum[:8])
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

func trackToChildSong(t domain.Track) ChildSong {
	artist := strings.TrimSpace(t.Artist)
	if artist == "" {
		artist = "Unknown Artist"
	}
	title := strings.TrimSpace(t.Title)
	if title == "" {
		title = t.ID
	}
	album := strings.TrimSpace(t.Album)
	artistID := makeArtistID(artist)
	albumID := makeAlbumID(artist, album)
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
		song.Starred = formatSubsonicTime(t.UpdatedAt)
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
