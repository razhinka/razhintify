package api

// ArtistRefDTO is a compact artist reference with canonical ID and display name.
type ArtistRefDTO struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// TrackDTO is the canonical REST API v1 representation of a track.
type TrackDTO struct {
	ID            string         `json:"id"`
	Title         string         `json:"title"`
	Artist        string         `json:"artist"`
	Artists       []ArtistRefDTO `json:"artists"`
	AlbumID       string         `json:"album_id"`
	Album         string         `json:"album"`
	AlbumArtist   string         `json:"album_artist"`
	AlbumArtists  []ArtistRefDTO `json:"album_artists"`
	Genre         string         `json:"genre,omitempty"`
	Year          int            `json:"year,omitempty"`
	TrackNumber   int            `json:"track_number,omitempty"`
	DurationSec   int            `json:"duration_sec"`
	FileExt       string         `json:"file_ext,omitempty"`
	MimeType      string         `json:"mime_type,omitempty"`
	FileSizeBytes int64          `json:"file_size_bytes,omitempty"`
	SourceType    string         `json:"source_type,omitempty"`
	IsStarred     bool           `json:"is_starred"`
	StarredAt     string         `json:"starred_at,omitempty"`
	AddedAt       string         `json:"added_at,omitempty"`
	StreamURL     string         `json:"stream_url"`
	CoverURL      string         `json:"cover_url"`
	Cached        bool           `json:"cached"`
}

// AlbumSummaryDTO is a summary representation of an album.
type AlbumSummaryDTO struct {
	ID            string         `json:"id"`
	Name          string         `json:"name"`
	DisplayArtist string         `json:"display_artist"`
	ArtistID      string         `json:"artist_id"`
	Artists       []ArtistRefDTO `json:"artists"`
	CoverURL      string         `json:"cover_url"`
	TrackCount    int            `json:"track_count"`
	DurationSec   int            `json:"duration_sec"`
	Year          int            `json:"year,omitempty"`
	IsStarred     bool           `json:"is_starred"`
	StarredAt     string         `json:"starred_at,omitempty"`
}

// AlbumDetailDTO includes the album summary and its sorted tracks.
type AlbumDetailDTO struct {
	AlbumSummaryDTO
	Tracks []TrackDTO `json:"tracks"`
}

// ArtistSummaryDTO is a summary representation of an artist with role-based counts.
type ArtistSummaryDTO struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	CoverURL       string `json:"cover_url"`
	AlbumCount     int    `json:"album_count"`
	AppearsOnCount int    `json:"appears_on_count"`
	TrackCount     int    `json:"track_count"`
}

// ArtistDetailDTO cleanly separates own albums, guest appearances, and favorite tracks.
type ArtistDetailDTO struct {
	ArtistSummaryDTO
	Albums         []AlbumSummaryDTO `json:"albums"`
	AppearsOn      []AlbumSummaryDTO `json:"appears_on"`
	FavoriteTracks []TrackDTO        `json:"favorite_tracks"`
}

// PlaylistSummaryDTO is a summary representation of a playlist.
type PlaylistSummaryDTO struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Comment    string `json:"comment,omitempty"`
	TrackCount int    `json:"track_count"`
	CoverURL   string `json:"cover_url"`
	UpdatedAt  string `json:"updated_at,omitempty"`
}

// PlaylistDetailDTO includes the playlist summary and its ordered tracks.
type PlaylistDetailDTO struct {
	PlaylistSummaryDTO
	Tracks []TrackDTO `json:"tracks"`
}

// PaginatedResponse wraps paginated list results.
type PaginatedResponse[T any] struct {
	Items  []T `json:"items"`
	Total  int `json:"total"`
	Offset int `json:"offset"`
	Limit  int `json:"limit"`
}

// SearchResponse returns matching artists, albums, and tracks for a query.
type SearchResponse struct {
	Query   string             `json:"query"`
	Artists []ArtistSummaryDTO `json:"artists"`
	Albums  []AlbumSummaryDTO  `json:"albums"`
	Tracks  []TrackDTO         `json:"tracks"`
}
