package subsonic

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"

	"razhintify/internal/audiotags"
	"razhintify/internal/domain"
)

func currentSubsonicUser(r *http.Request) string {
	username := r.FormValue("username")
	if username == "" {
		username = r.FormValue("u")
	}
	if username == "" {
		return "razhinka"
	}
	return username
}

func (s *Server) handleGetUser(w http.ResponseWriter, r *http.Request) {
	username := currentSubsonicUser(r)
	s.writeOK(w, r, SubsonicResponse{
		User: &User{
			Username:          username,
			ScrobblingEnabled: true,
			AdminRole:         true,
			SettingsRole:      true,
			DownloadRole:      true,
			UploadRole:        true,
			PlaylistRole:      true,
			CoverArtRole:      true,
			CommentRole:       true,
			StreamRole:        true,
			ShareRole:         true,
			Folder:            []int{1},
		},
	})
}

func (s *Server) handleGetMusicFolders(w http.ResponseWriter, r *http.Request) {
	s.writeOK(w, r, SubsonicResponse{
		MusicFolders: &MusicFolders{
			MusicFolder: []MusicFolder{
				{ID: 1, Name: "razhintify"},
			},
		},
	})
}

// buildLibraryViews aggregates tracks into artist and album indexes.
func buildLibraryViews(tracks []domain.Track) (
	artists []ArtistID3,
	artistAlbums map[string][]AlbumID3,
	albums []AlbumWithSongsID3,
) {
	artistMap := make(map[string]*ArtistID3)
	artistAlbumSet := make(map[string]map[string]struct{})
	albumMap := make(map[string]*AlbumWithSongsID3)
	albumArtists := resolveAlbumArtists(tracks)

	for _, t := range tracks {
		albArtist := albumArtists[t.ID]
		song := trackToChildSongWithAlbumArtist(t, albArtist)
		artID := song.ArtistID
		albID := song.AlbumID

		if _, ok := artistMap[artID]; !ok {
			artistMap[artID] = &ArtistID3{
				ID:       artID,
				Name:     albArtist,
				CoverArt: song.CoverArt,
			}
			artistAlbumSet[artID] = make(map[string]struct{})
		}
		if _, ok := artistAlbumSet[artID][albID]; !ok {
			artistAlbumSet[artID][albID] = struct{}{}
			artistMap[artID].AlbumCount++
		}

		alb, ok := albumMap[albID]
		if !ok {
			alb = &AlbumWithSongsID3{
				ID:       albID,
				Name:     song.Album,
				Artist:   albArtist,
				ArtistID: artID,
				CoverArt: song.CoverArt,
				Created:  song.Created,
				Song:     make([]ChildSong, 0),
			}
			albumMap[albID] = alb
		} else if strings.EqualFold(stripFeatSuffix(t.Artist), albArtist) {
			alb.CoverArt = song.CoverArt
		}
		alb.Song = append(alb.Song, song)
		alb.SongCount++
		alb.Duration += song.Duration
	}

	artists = make([]ArtistID3, 0, len(artistMap))
	for _, a := range artistMap {
		artists = append(artists, *a)
	}
	sort.Slice(artists, func(i, j int) bool {
		return strings.ToLower(artists[i].Name) < strings.ToLower(artists[j].Name)
	})

	albums = make([]AlbumWithSongsID3, 0, len(albumMap))
	artistAlbums = make(map[string][]AlbumID3)
	for _, alb := range albumMap {
		sort.Slice(alb.Song, func(i, j int) bool {
			if alb.Song[i].Track != alb.Song[j].Track {
				return alb.Song[i].Track < alb.Song[j].Track
			}
			return strings.ToLower(alb.Song[i].Title) < strings.ToLower(alb.Song[j].Title)
		})
		albums = append(albums, *alb)
		artistAlbums[alb.ArtistID] = append(artistAlbums[alb.ArtistID], AlbumID3{
			ID:        alb.ID,
			Name:      alb.Name,
			Artist:    alb.Artist,
			ArtistID:  alb.ArtistID,
			CoverArt:  alb.CoverArt,
			SongCount: alb.SongCount,
			Duration:  alb.Duration,
			Created:   alb.Created,
		})
	}
	sort.Slice(albums, func(i, j int) bool {
		return strings.ToLower(albums[i].Name) < strings.ToLower(albums[j].Name)
	})
	for artID := range artistAlbums {
		albs := artistAlbums[artID]
		sort.Slice(albs, func(i, j int) bool {
			return strings.ToLower(albs[i].Name) < strings.ToLower(albs[j].Name)
		})
		artistAlbums[artID] = albs
	}
	return artists, artistAlbums, albums
}

func indexBucket(name string) string {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return "#"
	}
	r := []rune(strings.ToUpper(trimmed))[0]
	if (r >= 'A' && r <= 'Z') || (r >= 'А' && r <= 'Я') {
		return string(r)
	}
	return "#"
}

func (s *Server) handleGetIndexes(w http.ResponseWriter, r *http.Request) {
	tracks, err := s.store.ListAllTracks(s.ctx(r))
	if err != nil {
		s.writeError(w, r, 0, err.Error())
		return
	}
	artists, _, _ := buildLibraryViews(tracks)
	buckets := make(map[string][]IndexArtist)
	for _, a := range artists {
		b := indexBucket(a.Name)
		buckets[b] = append(buckets[b], IndexArtist{
			ID:         a.ID,
			Name:       a.Name,
			AlbumCount: a.AlbumCount,
		})
	}
	keys := make([]string, 0, len(buckets))
	for k := range buckets {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	idxList := make([]Index, 0, len(keys))
	for _, k := range keys {
		idxList = append(idxList, Index{Name: k, Artist: buckets[k]})
	}
	s.writeOK(w, r, SubsonicResponse{
		Indexes: &Indexes{
			LastModified:    time.Now().UTC().UnixMilli(),
			IgnoredArticles: "The El La Los Las Le Les",
			Index:           idxList,
		},
	})
}

func (s *Server) handleGetMusicDirectory(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.FormValue("id"))
	tracks, err := s.store.ListAllTracks(s.ctx(r))
	if err != nil {
		s.writeError(w, r, 0, err.Error())
		return
	}
	_, _, albums := buildLibraryViews(tracks)
	for _, alb := range albums {
		if alb.ID == id {
			s.writeOK(w, r, SubsonicResponse{
				Directory: &Directory{
					ID:    alb.ID,
					Name:  alb.Name,
					Child: alb.Song,
				},
			})
			return
		}
	}
	children := make([]ChildSong, 0)
	for _, t := range tracks {
		song := trackToChildSong(t)
		if song.ArtistID == id || t.ID == id {
			children = append(children, song)
		}
	}
	s.writeOK(w, r, SubsonicResponse{
		Directory: &Directory{
			ID:    id,
			Name:  "Library",
			Child: children,
		},
	})
}

func (s *Server) handleGetArtists(w http.ResponseWriter, r *http.Request) {
	tracks, err := s.store.ListAllTracks(s.ctx(r))
	if err != nil {
		s.writeError(w, r, 0, err.Error())
		return
	}
	artists, _, _ := buildLibraryViews(tracks)
	buckets := make(map[string][]ArtistID3)
	for _, a := range artists {
		b := indexBucket(a.Name)
		buckets[b] = append(buckets[b], a)
	}
	keys := make([]string, 0, len(buckets))
	for k := range buckets {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	idxList := make([]IndexID3, 0, len(keys))
	for _, k := range keys {
		idxList = append(idxList, IndexID3{Name: k, Artist: buckets[k]})
	}
	s.writeOK(w, r, SubsonicResponse{
		Artists: &ArtistsID3{
			IgnoredArticles: "The El La Los Las Le Les",
			Index:           idxList,
		},
	})
}

func (s *Server) handleGetArtist(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.FormValue("id"))
	if id == "" {
		s.writeError(w, r, 10, "missing id parameter")
		return
	}
	tracks, err := s.store.ListAllTracks(s.ctx(r))
	if err != nil {
		s.writeError(w, r, 0, err.Error())
		return
	}
	artists, artistAlbums, _ := buildLibraryViews(tracks)
	starredAlbums, _ := s.store.ListStarredAlbums(s.ctx(r))
	for _, a := range artists {
		if a.ID == id {
			albs := artistAlbums[id]
			if albs == nil {
				albs = make([]AlbumID3, 0)
			}
			for i := range albs {
				if ts, ok := starredAlbums[albs[i].ID]; ok {
					albs[i].Starred = formatSubsonicTime(ts)
				}
			}
			s.writeOK(w, r, SubsonicResponse{
				Artist: &ArtistWithAlbums{
					ID:         a.ID,
					Name:       a.Name,
					CoverArt:   a.CoverArt,
					AlbumCount: len(albs),
					Album:      albs,
				},
			})
			return
		}
	}
	s.writeError(w, r, 70, "artist not found")
}

func (s *Server) handleGetAlbum(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.FormValue("id"))
	if id == "" {
		s.writeError(w, r, 10, "missing id parameter")
		return
	}
	tracks, err := s.store.ListAllTracks(s.ctx(r))
	if err != nil {
		s.writeError(w, r, 0, err.Error())
		return
	}
	_, _, albums := buildLibraryViews(tracks)
	starredAlbums, _ := s.store.ListStarredAlbums(s.ctx(r))
	for _, alb := range albums {
		if alb.ID == id {
			if ts, ok := starredAlbums[alb.ID]; ok {
				alb.Starred = formatSubsonicTime(ts)
			}
			s.writeOK(w, r, SubsonicResponse{Album: &alb})
			return
		}
	}

	// Fallback if client requested a single track or src_ candidate ID as albumId.
	canonicalID := s.resolveCanonicalID(id)
	for _, t := range tracks {
		if t.ID == canonicalID || t.ID == id {
			song := trackToChildSong(t)
			s.writeOK(w, r, SubsonicResponse{
				Album: &AlbumWithSongsID3{
					ID:        id,
					Name:      song.Album,
					Artist:    song.Artist,
					ArtistID:  song.ArtistID,
					CoverArt:  song.CoverArt,
					SongCount: 1,
					Duration:  song.Duration,
					Created:   song.Created,
					Song:      []ChildSong{song},
				},
			})
			return
		}
	}
	if cand, ok := s.getCandidate(id); ok {
		song := candidateToChildSong(id, cand)
		s.writeOK(w, r, SubsonicResponse{
			Album: &AlbumWithSongsID3{
				ID:        id,
				Name:      song.Album,
				Artist:    song.Artist,
				CoverArt:  song.CoverArt,
				SongCount: 1,
				Duration:  song.Duration,
				Created:   song.Created,
				Song:      []ChildSong{song},
			},
		})
		return
	}

	s.writeError(w, r, 70, "album not found")
}

func paginateRange(total, offset, size int) (int, int) {
	if offset < 0 {
		offset = 0
	}
	if offset >= total {
		return total, total
	}
	if size <= 0 {
		size = 20
	}
	end := offset + size
	if end > total {
		end = total
	}
	return offset, end
}

func (s *Server) handleGetAlbumList(w http.ResponseWriter, r *http.Request) {
	ctx := s.ctx(r)
	tracks, err := s.store.ListAllTracks(ctx)
	if err != nil {
		s.writeError(w, r, 0, err.Error())
		return
	}
	_, _, albums := buildLibraryViews(tracks)
	starredAlbums, _ := s.store.ListStarredAlbums(ctx)
	if strings.EqualFold(strings.TrimSpace(r.FormValue("type")), "starred") {
		filtered := make([]AlbumWithSongsID3, 0, len(starredAlbums))
		for _, alb := range albums {
			if _, ok := starredAlbums[alb.ID]; ok {
				filtered = append(filtered, alb)
			}
		}
		albums = filtered
	}
	offset, _ := strconv.Atoi(r.FormValue("offset"))
	size, _ := strconv.Atoi(r.FormValue("size"))
	start, end := paginateRange(len(albums), offset, size)

	items := make([]ChildSong, 0, end-start)
	for _, alb := range albums[start:end] {
		starredStr := ""
		if ts, ok := starredAlbums[alb.ID]; ok {
			starredStr = formatSubsonicTime(ts)
		}
		items = append(items, ChildSong{
			ID:       alb.ID,
			IsDir:    true,
			Title:    alb.Name,
			Album:    alb.Name,
			Artist:   alb.Artist,
			CoverArt: alb.CoverArt,
			Duration: alb.Duration,
			Created:  alb.Created,
			AlbumID:  alb.ID,
			ArtistID: alb.ArtistID,
			Starred:  starredStr,
		})
	}
	s.writeOK(w, r, SubsonicResponse{AlbumList: &AlbumList{Album: items}})
}

func (s *Server) handleGetAlbumList2(w http.ResponseWriter, r *http.Request) {
	tracks, err := s.store.ListAllTracks(s.ctx(r))
	if err != nil {
		s.writeError(w, r, 0, err.Error())
		return
	}
	_, _, albums := buildLibraryViews(tracks)
	starredAlbums, _ := s.store.ListStarredAlbums(s.ctx(r))
	if strings.EqualFold(strings.TrimSpace(r.FormValue("type")), "starred") {
		filtered := make([]AlbumWithSongsID3, 0, len(starredAlbums))
		for _, alb := range albums {
			if _, ok := starredAlbums[alb.ID]; ok {
				filtered = append(filtered, alb)
			}
		}
		albums = filtered
	}
	offset, _ := strconv.Atoi(r.FormValue("offset"))
	size, _ := strconv.Atoi(r.FormValue("size"))
	start, end := paginateRange(len(albums), offset, size)

	items := make([]AlbumID3, 0, end-start)
	for _, alb := range albums[start:end] {
		starredStr := ""
		if ts, ok := starredAlbums[alb.ID]; ok {
			starredStr = formatSubsonicTime(ts)
		}
		items = append(items, AlbumID3{
			ID:        alb.ID,
			Name:      alb.Name,
			Artist:    alb.Artist,
			ArtistID:  alb.ArtistID,
			CoverArt:  alb.CoverArt,
			SongCount: alb.SongCount,
			Duration:  alb.Duration,
			Created:   alb.Created,
			Starred:   starredStr,
		})
	}
	s.writeOK(w, r, SubsonicResponse{AlbumList2: &AlbumList2{Album: items}})
}

func (s *Server) handleGetSong(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.FormValue("id"))
	if id == "" {
		s.writeError(w, r, 10, "missing id parameter")
		return
	}
	canonicalID := s.resolveCanonicalID(id)
	t, err := s.store.GetTrackByID(s.ctx(r), canonicalID)
	if err == nil {
		song := trackToChildSong(*t)
		s.writeOK(w, r, SubsonicResponse{Song: &song})
		return
	}
	if !errors.Is(err, domain.ErrTrackNotFound) {
		s.writeError(w, r, 0, err.Error())
		return
	}
	if cand, ok := s.getCandidate(id); ok {
		song := candidateToChildSong(id, cand)
		s.writeOK(w, r, SubsonicResponse{Song: &song})
		return
	}
	s.writeError(w, r, 70, "song not found")
}

func parseCountParam(r *http.Request, key string, defaultVal int) int {
	if !r.Form.Has(key) {
		return defaultVal
	}
	v, err := strconv.Atoi(strings.TrimSpace(r.FormValue(key)))
	if err != nil || v < 0 {
		return defaultVal
	}
	return v
}

func parseOffsetParam(r *http.Request, key string) int {
	v, err := strconv.Atoi(strings.TrimSpace(r.FormValue(key)))
	if err != nil || v < 0 {
		return 0
	}
	return v
}

func slicePageRange(total, offset, count int) (int, int) {
	if count <= 0 || offset >= total {
		return total, total
	}
	if offset < 0 {
		offset = 0
	}
	end := offset + count
	if end > total {
		end = total
	}
	return offset, end
}

func (s *Server) handleSearch3(w http.ResponseWriter, r *http.Request) {
	query := strings.TrimSpace(r.FormValue("query"))
	songCount := parseCountParam(r, "songCount", 20)
	songOffset := parseOffsetParam(r, "songOffset")
	albumCount := parseCountParam(r, "albumCount", 20)
	albumOffset := parseOffsetParam(r, "albumOffset")
	artistCount := parseCountParam(r, "artistCount", 20)
	artistOffset := parseOffsetParam(r, "artistOffset")

	tracks, err := s.store.ListAllTracks(s.ctx(r))
	if err != nil {
		s.writeError(w, r, 0, err.Error())
		return
	}

	qLower := strings.ToLower(strings.Trim(query, `"'`))
	localByID := make(map[string]domain.Track, len(tracks))
	matchedTracks := make([]domain.Track, 0)

	for _, t := range tracks {
		localByID[t.ID] = t
		if qLower == "" ||
			strings.Contains(strings.ToLower(t.Title), qLower) ||
			strings.Contains(strings.ToLower(t.Artist), qLower) ||
			strings.Contains(strings.ToLower(t.Album), qLower) {
			matchedTracks = append(matchedTracks, t)
		}
	}

	albumArtists := resolveAlbumArtists(tracks)
	sStart, sEnd := slicePageRange(len(matchedTracks), songOffset, songCount)
	songs := make([]ChildSong, 0, sEnd-sStart)
	for _, t := range matchedTracks[sStart:sEnd] {
		songs = append(songs, trackToChildSongWithAlbumArtist(t, albumArtists[t.ID]))
	}

	// Only real library tracks populate artists and albums; external src_ candidates never pollute them.
	allArtists, _, allAlbums := buildLibraryViews(matchedTracks)
	aStart, aEnd := slicePageRange(len(allArtists), artistOffset, artistCount)
	artists := make([]ArtistID3, 0, aEnd-aStart)
	artists = append(artists, allArtists[aStart:aEnd]...)

	starredAlbums, _ := s.store.ListStarredAlbums(s.ctx(r))
	filteredAlbums := make([]AlbumID3, 0, len(allAlbums))
	for _, alb := range allAlbums {
		if alb.Name == "" || alb.Name == "Singles" {
			continue
		}
		starredStr := ""
		if ts, ok := starredAlbums[alb.ID]; ok {
			starredStr = formatSubsonicTime(ts)
		}
		filteredAlbums = append(filteredAlbums, AlbumID3{
			ID:        alb.ID,
			Name:      alb.Name,
			Artist:    alb.Artist,
			ArtistID:  alb.ArtistID,
			CoverArt:  alb.CoverArt,
			SongCount: alb.SongCount,
			Duration:  alb.Duration,
			Created:   alb.Created,
			Starred:   starredStr,
		})
	}
	albStart, albEnd := slicePageRange(len(filteredAlbums), albumOffset, albumCount)
	albumID3s := make([]AlbumID3, 0, albEnd-albStart)
	albumID3s = append(albumID3s, filteredAlbums[albStart:albEnd]...)

	if qLower != "" && songOffset == 0 && s.resolver != nil && len(songs) < songCount {
		cands, searchErr := s.resolver.Search(s.ctx(r), strings.Trim(query, `"'`))
		if searchErr != nil {
			log.Printf("[Subsonic] search3 resolver error for %q: %v", query, searchErr)
		} else {
			seen := make(map[string]struct{}, len(songs))
			for _, song := range songs {
				seen[song.ID] = struct{}{}
			}
			for _, cand := range cands {
				if len(songs) >= songCount {
					break
				}
				canonicalID := domain.GenerateTrackID(cand.Artist, cand.Title)
				if _, already := seen[canonicalID]; already {
					continue
				}
				if t, exists := localByID[canonicalID]; exists {
					songs = append(songs, trackToChildSong(t))
					seen[canonicalID] = struct{}{}
					continue
				}
				srcID := makeCandidateID(cand)
				if _, already := seen[srcID]; already {
					continue
				}
				s.UpsertCandidate(srcID, cand)
				songs = append(songs, candidateToChildSong(srcID, cand))
				seen[srcID] = struct{}{}
			}
		}
	}

	s.writeOK(w, r, SubsonicResponse{
		SearchResult3: &SearchResult3{
			Artist: artists,
			Album:  albumID3s,
			Song:   songs,
		},
	})
}

func (s *Server) handleStream(w http.ResponseWriter, r *http.Request) {
	rawID := strings.TrimSpace(r.FormValue("id"))
	if rawID == "" {
		http.Error(w, "missing id parameter", http.StatusBadRequest)
		return
	}

	canonicalID := s.resolveCanonicalID(rawID)
	ctx := s.ctx(r)

	// Fast path: check local cache on disk.
	if cached, err := s.store.GetLocalCache(ctx, canonicalID); err == nil && cached != nil {
		if info, statErr := os.Stat(cached.LocalPath); statErr == nil && !info.IsDir() && info.Size() > 0 {
			servePath := cached.LocalPath
			serveMime := ""

			// Chromium/Feishin cannot decode ALAC inside .m4a; losslessly convert to FLAC once.
			if strings.EqualFold(filepath.Ext(servePath), ".m4a") && audiotags.IsALAC(ctx, servePath) {
				if flacPath, _, convErr := s.doSingleFlight("alac::"+canonicalID, func() (string, domain.FileExt, error) {
					dstPath := strings.TrimSuffix(servePath, filepath.Ext(servePath)) + ".flac"
					if err := audiotags.ConvertALACToFLAC(context.Background(), servePath, dstPath); err != nil {
						return "", "", err
					}
					st, stErr := os.Stat(dstPath)
					if stErr != nil {
						return "", "", stErr
					}
					if tr, tErr := s.store.GetTrackByID(context.Background(), canonicalID); tErr == nil {
						tr.FileExt = domain.ExtFLAC
						tr.MimeType = domain.ExtFLAC.MimeType()
						tr.FileSizeBytes = st.Size()
						tr.UpdatedAt = time.Now().UTC()
						_ = s.store.UpsertTrack(context.Background(), *tr)
					}
					_ = s.store.UpsertLocalCache(context.Background(), domain.LocalCacheEntry{
						TrackID:        canonicalID,
						LocalPath:      dstPath,
						SizeBytes:      st.Size(),
						LastAccessedAt: time.Now().UTC(),
						IsPinned:       cached.IsPinned,
					})
					_ = os.Remove(servePath)
					return dstPath, domain.ExtFLAC, nil
				}); convErr == nil && flacPath != "" {
					servePath = flacPath
					serveMime = domain.ExtFLAC.MimeType()
				} else if convErr != nil {
					log.Printf("[Stream] ALAC->FLAC convert %s failed: %v", canonicalID, convErr)
				}
			}

			_ = s.store.TouchLocalCache(ctx, canonicalID)
			if t, tErr := s.store.GetTrackByID(ctx, canonicalID); tErr == nil {
				if t.DurationSec == 0 {
					if dur := audiotags.ProbeDurationSec(ctx, servePath); dur > 0 {
						t.DurationSec = dur
						_ = s.store.UpsertTrack(ctx, *t)
					}
				}
				if serveMime == "" {
					serveMime = t.MimeType
				}
			}
			if serveMime != "" {
				w.Header().Set("Content-Type", serveMime)
			}
			w.Header().Set("Cache-Control", "no-store")
			http.ServeFile(w, r, servePath)
			return
		}
	}

	// Slow path protected by singleflight so concurrent player requests trigger only one download.
	localPath, ext, err := s.doSingleFlight(canonicalID, func() (string, domain.FileExt, error) {
		dlCtx, cancel := context.WithTimeout(context.Background(), s.cfg.DownloadTimeout)
		defer cancel()

		// Re-check cache inside singleflight in case another goroutine just finished.
		if cached, cErr := s.store.GetLocalCache(dlCtx, canonicalID); cErr == nil && cached != nil {
			if info, statErr := os.Stat(cached.LocalPath); statErr == nil && !info.IsDir() && info.Size() > 0 {
				var e domain.FileExt
				if t, tErr := s.store.GetTrackByID(dlCtx, canonicalID); tErr == nil {
					e = t.FileExt
					if t.DurationSec == 0 {
						if dur := audiotags.ProbeDurationSec(dlCtx, cached.LocalPath); dur > 0 {
							t.DurationSec = dur
							_ = s.store.UpsertTrack(dlCtx, *t)
						}
					}
				}
				return cached.LocalPath, e, nil
			}
		}

		existingTrack, trackErr := s.store.GetTrackByID(dlCtx, canonicalID)
		if trackErr != nil && !errors.Is(trackErr, domain.ErrTrackNotFound) {
			return "", "", trackErr
		}

		// Try Google Drive if the track is already backed up in cloud storage.
		if existingTrack != nil && existingTrack.GDriveFileID != "" && s.cloud != nil {
			ext := existingTrack.FileExt
			if ext == "" {
				ext = domain.ExtMP3
			}
			destPath := filepath.Join(s.cfg.AudioDir, canonicalID+"."+string(ext))
			rc, dlErr := s.cloud.DownloadFile(dlCtx, existingTrack.GDriveFileID)
			if dlErr == nil {
				writeErr := writeReaderToFile(rc, destPath)
				_ = rc.Close()
				if writeErr == nil {
					if existingTrack.DurationSec == 0 {
						if dur := audiotags.ProbeDurationSec(dlCtx, destPath); dur > 0 {
							existingTrack.DurationSec = dur
							_ = s.store.UpsertTrack(dlCtx, *existingTrack)
						}
					}
					if info, sErr := os.Stat(destPath); sErr == nil {
						_ = s.store.UpsertLocalCache(dlCtx, domain.LocalCacheEntry{
							TrackID:        canonicalID,
							LocalPath:      destPath,
							SizeBytes:      info.Size(),
							LastAccessedAt: time.Now().UTC(),
							IsPinned:       existingTrack.IsStarred || existingTrack.SourceType == domain.SourceManual,
						})
					}
					return destPath, ext, nil
				}
			}
		}

		// Resolve candidate(s) from search cache or existing track metadata.
		var candidates []domain.AudioCandidate
		if c, ok := s.getCandidate(rawID); ok {
			candidates = append(candidates, c)
		} else if existingTrack != nil {
			if existingTrack.SourceURL == "" || strings.HasPrefix(existingTrack.SourceURL, "spotify:") || existingTrack.SourceType == "spotify" {
				if s.resolver != nil {
					query := strings.TrimSpace(existingTrack.Artist + " " + existingTrack.Title)
					if query != "" {
						if cands, searchErr := s.resolver.Search(dlCtx, query); searchErr == nil {
							candidates = RankCandidates(cands, *existingTrack)
						}
					}
				}
			} else {
				candidates = append(candidates, domain.AudioCandidate{
					Provider:     existingTrack.SourceType,
					Title:        existingTrack.Title,
					Artist:       existingTrack.Artist,
					Album:        existingTrack.Album,
					DurationSec:  existingTrack.DurationSec,
					WebpageURL:   existingTrack.SourceURL,
					ThumbnailURL: existingTrack.CoverURL,
				})
			}
		}
		if len(candidates) == 0 || s.resolver == nil {
			return "", "", fmt.Errorf("track %s is not cached locally and has no resolvable source", rawID)
		}

		var (
			cand         domain.AudioCandidate
			fetchedPath  string
			fetchedExt   domain.FileExt
			fetchErr     error
			hitmosFailed bool
		)
		attempts := 0
		for _, c := range candidates {
			if c.Provider == domain.SourceHitmos && hitmosFailed {
				continue
			}
			if attempts >= 6 {
				break
			}
			attempts++
			p, ext, err := s.resolver.FetchOriginal(dlCtx, c, s.cfg.TempDir)
			if err == nil {
				cand = c
				fetchedPath = p
				fetchedExt = ext
				fetchErr = nil
				break
			}
			if c.Provider == domain.SourceHitmos && strings.Contains(err.Error(), "403") {
				hitmosFailed = true
			}
			log.Printf("[Stream] candidate %d (%s: %s) failed for %s: %v", attempts, c.Provider, c.WebpageURL, rawID, err)
			fetchErr = err
		}
		if fetchErr != nil {
			return "", "", fetchErr
		}
		fetchedExt = domain.NormalizeExt(string(fetchedExt))
		if fetchedExt == "" {
			fetchedExt = domain.ExtM4A
		}
		destPath := filepath.Join(s.cfg.AudioDir, canonicalID+"."+string(fetchedExt))
		if moveErr := moveFile(fetchedPath, destPath); moveErr != nil {
			return "", "", moveErr
		}

		info, statErr := os.Stat(destPath)
		if statErr != nil {
			return "", "", statErr
		}

		sourceURL := cand.WebpageURL
		if sourceURL == "" {
			sourceURL = cand.DownloadURL
		}
		isStarred := existingTrack != nil && existingTrack.IsStarred
		track := domain.Track{
			ID:            canonicalID,
			Title:         strings.TrimSpace(cand.Title),
			Artist:        strings.TrimSpace(cand.Artist),
			Album:         strings.TrimSpace(cand.Album),
			DurationSec:   cand.DurationSec,
			FileExt:       fetchedExt,
			MimeType:      fetchedExt.MimeType(),
			FileSizeBytes: info.Size(),
			SourceType:    cand.Provider,
			SourceURL:     sourceURL,
			CoverURL:      cand.ThumbnailURL,
			IsStarred:     isStarred,
		}
		if existingTrack != nil {
			if existingTrack.Title != "" {
				track.Title = existingTrack.Title
			}
			if existingTrack.Artist != "" {
				track.Artist = existingTrack.Artist
			}
			if existingTrack.Album != "" {
				track.Album = existingTrack.Album
			}
			if existingTrack.Genre != "" {
				track.Genre = existingTrack.Genre
			}
			if existingTrack.Year != 0 {
				track.Year = existingTrack.Year
			}
			if existingTrack.TrackNumber != 0 {
				track.TrackNumber = existingTrack.TrackNumber
			}
			if track.SourceType == "" {
				track.SourceType = existingTrack.SourceType
			}
			if existingTrack.CoverURL != "" {
				track.CoverURL = existingTrack.CoverURL
			}
			if track.DurationSec == 0 {
				track.DurationSec = existingTrack.DurationSec
			}
			track.GDriveFileID = existingTrack.GDriveFileID
			track.GDriveCoverID = existingTrack.GDriveCoverID
		}
		if track.DurationSec == 0 {
			track.DurationSec = audiotags.ProbeDurationSec(dlCtx, destPath)
		}
		if err := s.store.UpsertTrack(dlCtx, track); err != nil {
			return "", "", err
		}
		if err := s.store.UpsertLocalCache(dlCtx, domain.LocalCacheEntry{
			TrackID:        canonicalID,
			LocalPath:      destPath,
			SizeBytes:      info.Size(),
			LastAccessedAt: time.Now().UTC(),
			IsPinned:       track.SourceType == domain.SourceManual,
		}); err != nil {
			return "", "", err
		}

		return destPath, fetchedExt, nil
	})
	if err != nil {
		log.Printf("[Stream] id=%s canonical=%s err=%v", rawID, canonicalID, err)
		http.Error(w, "stream unavailable: "+err.Error(), http.StatusNotFound)
		return
	}

	if mime := ext.MimeType(); mime != "" && mime != "application/octet-stream" {
		w.Header().Set("Content-Type", mime)
	}
	w.Header().Set("Cache-Control", "no-store")
	http.ServeFile(w, r, localPath)
}

func isValidImageHeader(b []byte) bool {
	return audiotags.IsValidImageHeader(b)
}

func (s *Server) coverCacheCandidates(id, canonicalID string) []string {
	ids := []string{canonicalID}
	if id != canonicalID {
		ids = append(ids, id)
	}
	exts := []string{".img", ".jpg", ".jpeg", ".png", ".webp", ".gif"}
	paths := make([]string, 0, len(ids)*len(exts))
	for _, cid := range ids {
		for _, ext := range exts {
			paths = append(paths, filepath.Join(s.cfg.CoversDir, cid+ext))
		}
	}
	return paths
}

func (s *Server) handleGetCoverArt(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.FormValue("id"))
	if id == "" {
		http.Error(w, "missing id", http.StatusBadRequest)
		return
	}
	canonicalID := s.resolveCanonicalID(id)

	// 1. Check disk cache and purge corrupted/HTML files.
	for _, path := range s.coverCacheCandidates(id, canonicalID) {
		f, err := os.Open(path)
		if err != nil {
			continue
		}
		header := make([]byte, 12)
		n, readErr := io.ReadFull(f, header)
		if readErr != nil && !errors.Is(readErr, io.ErrUnexpectedEOF) {
			_ = f.Close()
			_ = os.Remove(path)
			continue
		}
		if !isValidImageHeader(header[:n]) {
			_ = f.Close()
			log.Printf("[CoverArt] removing corrupted cache file %s", path)
			_ = os.Remove(path)
			continue
		}
		_ = f.Close()

		data, err := os.ReadFile(path)
		if err != nil || !isValidImageHeader(data) {
			_ = os.Remove(path)
			continue
		}
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Content-Type", http.DetectContentType(data))
		_, _ = w.Write(data)
		return
	}

	// 2. Resolve image-only cover URL (strictly CoverURL or ThumbnailURL; never SourceURL/WebpageURL).
	var coverURL string
	var gdriveCoverID string
	var existingTrack *domain.Track
	if cand, ok := s.getCandidate(id); ok && cand.ThumbnailURL != "" {
		coverURL = cand.ThumbnailURL
	}
	if t, err := s.store.GetTrackByID(s.ctx(r), canonicalID); err == nil && t != nil {
		existingTrack = t
		if coverURL == "" {
			coverURL = t.CoverURL
		}
		gdriveCoverID = t.GDriveCoverID
	}

	// 3. Download from HTTP cover URL.
	if coverURL != "" {
		if imgBytes, ok := s.fetchAndCacheCover(s.ctx(r), id, canonicalID, coverURL); ok {
			w.Header().Set("Content-Type", http.DetectContentType(imgBytes))
			_, _ = w.Write(imgBytes)
			return
		}
	}

	// 4. Fallback to Google Drive cover if available.
	if gdriveCoverID != "" && s.cloud != nil {
		rc, err := s.cloud.DownloadFile(s.ctx(r), gdriveCoverID)
		if err == nil {
			imgBytes, readErr := io.ReadAll(io.LimitReader(rc, 10<<20))
			_ = rc.Close()
			if readErr == nil && isValidImageHeader(imgBytes) {
				cachePath := filepath.Join(s.cfg.CoversDir, canonicalID+".img")
				_ = os.WriteFile(cachePath, imgBytes, 0o644)
				w.Header().Set("Content-Type", http.DetectContentType(imgBytes))
				_, _ = w.Write(imgBytes)
				return
			}
		} else {
			log.Printf("[CoverArt] id=%s gdrive_cover_id=%s err=%v", id, gdriveCoverID, err)
		}
	}

	// 5. Fallback: extract embedded cover art from local audio file if present.
	audioPath := s.resolveLocalAudioFile(s.ctx(r), canonicalID)
	if audioPath != "" {
		if tags, tagErr := audiotags.ExtractFile(audioPath); tagErr == nil && len(tags.Picture) > 0 {
			cachePath := filepath.Join(s.cfg.CoversDir, canonicalID+".img")
			_ = os.WriteFile(cachePath, tags.Picture, 0o644)
			w.Header().Set("Content-Type", http.DetectContentType(tags.Picture))
			_, _ = w.Write(tags.Picture)
			return
		}
	}

	// 6. Fallback: lazily search cover art for virtual Spotify tracks.
	if existingTrack != nil && existingTrack.CoverURL == "" && existingTrack.GDriveCoverID == "" && audioPath == "" && existingTrack.SourceType == "spotify" && s.resolver != nil {
		query := strings.TrimSpace(existingTrack.Artist + " " + existingTrack.Title)
		if query != "" {
			if cands, searchErr := s.resolver.Search(s.ctx(r), query); searchErr == nil {
				for _, cand := range cands {
					if s.ctx(r).Err() != nil {
						return
					}
					if cand.ThumbnailURL == "" || strings.Contains(cand.ThumbnailURL, "no-cover") {
						continue
					}
					if imgBytes, ok := s.fetchAndCacheCover(s.ctx(r), id, canonicalID, cand.ThumbnailURL); ok {
						existingTrack.CoverURL = cand.ThumbnailURL
						_ = s.store.UpsertTrack(s.ctx(r), *existingTrack)
						w.Header().Set("Cache-Control", "no-cache")
						w.Header().Set("Content-Type", http.DetectContentType(imgBytes))
						_, _ = w.Write(imgBytes)
						return
					}
				}
			}
		}
	}

	http.NotFound(w, r)
}

func (s *Server) fetchAndCacheCover(ctx context.Context, id, canonicalID, coverURL string) ([]byte, bool) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, coverURL, nil)
	if err != nil {
		return nil, false
	}
	resp, err := s.httpCli.Do(req)
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			log.Printf("[CoverArt] id=%s url=%s err=%v", id, coverURL, err)
		}
		return nil, false
	}
	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	imgBytes, readErr := io.ReadAll(io.LimitReader(resp.Body, 10<<20))
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || readErr != nil || !strings.HasPrefix(ct, "image/") || !isValidImageHeader(imgBytes) {
		log.Printf("[CoverArt] id=%s url=%s err=invalid image response (status=%d ct=%q len=%d)", id, coverURL, resp.StatusCode, ct, len(imgBytes))
		return nil, false
	}
	cachePath := filepath.Join(s.cfg.CoversDir, canonicalID+".img")
	_ = os.WriteFile(cachePath, imgBytes, 0o644)
	return imgBytes, true
}

var candidatePenaltyKeywords = []string{
	"live",
	"cover",
	"remix",
	"nightcore",
	"slowed",
	"8d",
	"karaoke",
	"instrumental",
}

func pickBestCandidate(cands []domain.AudioCandidate, target domain.Track) (domain.AudioCandidate, bool) {
	return PickBestCandidate(cands, target)
}

// PickBestCandidate selects the best downloadable AudioCandidate for target using
// keyword penalties (live, cover, remix, etc.), duration proximity, and artist/title matching.
func PickBestCandidate(cands []domain.AudioCandidate, target domain.Track) (domain.AudioCandidate, bool) {
	ranked := RankCandidates(cands, target)
	if len(ranked) == 0 {
		return domain.AudioCandidate{}, false
	}
	return ranked[0], true
}

// RankCandidates filters out non-downloadable metadata-only candidates (such as Deezer
// without a direct DownloadURL) and sorts the remaining candidates best-first.
func RankCandidates(cands []domain.AudioCandidate, target domain.Track) []domain.AudioCandidate {
	var valid []domain.AudioCandidate
	for _, c := range cands {
		if c.WebpageURL == "" && c.DownloadURL == "" {
			continue
		}
		if c.Provider == domain.SourceDeezer && strings.TrimSpace(c.DownloadURL) == "" {
			continue
		}
		valid = append(valid, c)
	}
	if len(valid) == 0 {
		return nil
	}

	targetTokens := tokenizeLowerWords(target.Title)
	targetTitle := strings.ToLower(strings.TrimSpace(target.Title))
	targetArtist := strings.ToLower(strings.TrimSpace(target.Artist))

	type scored struct {
		cand  domain.AudioCandidate
		score int
	}
	items := make([]scored, 0, len(valid))
	for _, c := range valid {
		items = append(items, scored{
			cand:  c,
			score: scoreCandidate(c, target, targetTokens, targetTitle, targetArtist),
		})
	}
	sort.SliceStable(items, func(i, j int) bool {
		return items[i].score > items[j].score
	})

	out := make([]domain.AudioCandidate, len(items))
	for i, it := range items {
		out[i] = it.cand
	}
	return out
}

func scoreCandidate(
	c domain.AudioCandidate,
	target domain.Track,
	targetTokens map[string]struct{},
	targetTitle, targetArtist string,
) int {
	score := 0
	if c.Provider == domain.SourceYouTube {
		score += 15
	}

	candTokens := tokenizeLowerWords(c.Title)
	for _, kw := range candidatePenaltyKeywords {
		if _, inCand := candTokens[kw]; inCand {
			if _, inTarget := targetTokens[kw]; !inTarget {
				score -= 50
			}
		}
	}

	if target.DurationSec > 0 && c.DurationSec > 0 {
		diff := c.DurationSec - target.DurationSec
		if diff < 0 {
			diff = -diff
		}
		switch {
		case diff <= 10:
			score += 50 + (10 - diff)
		case diff <= 20:
			score += 20 + (20 - diff)
		case diff > 60:
			score -= 20
		}
	}

	candTitle := strings.ToLower(strings.TrimSpace(c.Title))
	candArtist := strings.ToLower(strings.TrimSpace(c.Artist))

	if targetTitle != "" {
		if candTitle == targetTitle {
			score += 30
		} else if strings.Contains(candTitle, targetTitle) {
			score += 15
		}
	}
	if targetArtist != "" {
		if candArtist == targetArtist {
			score += 25
		} else if strings.Contains(candArtist, targetArtist) || strings.Contains(candTitle, targetArtist) {
			score += 15
		}
	}

	return score
}

func tokenizeLowerWords(s string) map[string]struct{} {
	words := strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	set := make(map[string]struct{}, len(words))
	for _, w := range words {
		set[w] = struct{}{}
	}
	return set
}

func (s *Server) resolveLocalAudioFile(ctx context.Context, trackID string) string {
	if cached, err := s.store.GetLocalCache(ctx, trackID); err == nil && cached != nil && cached.LocalPath != "" {
		if info, statErr := os.Stat(cached.LocalPath); statErr == nil && !info.IsDir() {
			return cached.LocalPath
		}
	}
	if t, err := s.store.GetTrackByID(ctx, trackID); err == nil && t != nil && t.FileExt != "" {
		candidate := filepath.Join(s.cfg.AudioDir, trackID+"."+string(t.FileExt))
		if info, statErr := os.Stat(candidate); statErr == nil && !info.IsDir() {
			return candidate
		}
	}
	return ""
}

func (s *Server) handleStar(w http.ResponseWriter, r *http.Request, starred bool) {
	ctx := s.ctx(r)
	ids := r.Form["id"]
	albumIDs := r.Form["albumId"]
	artistIDs := r.Form["artistId"]

	for _, rawID := range ids {
		rawID = strings.TrimSpace(rawID)
		if rawID == "" {
			continue
		}
		canonicalID := s.resolveCanonicalID(rawID)

		if _, err := s.store.GetTrackByID(ctx, canonicalID); errors.Is(err, domain.ErrTrackNotFound) {
			if starred {
				if cand, ok := s.getCandidate(rawID); ok {
					sourceURL := cand.WebpageURL
					if sourceURL == "" {
						sourceURL = cand.DownloadURL
					}
					_ = s.store.UpsertTrack(ctx, domain.Track{
						ID:          canonicalID,
						Title:       strings.TrimSpace(cand.Title),
						Artist:      strings.TrimSpace(cand.Artist),
						Album:       strings.TrimSpace(cand.Album),
						DurationSec: cand.DurationSec,
						SourceType:  cand.Provider,
						SourceURL:   sourceURL,
						CoverURL:    cand.ThumbnailURL,
						IsStarred:   true,
					})
				}
			}
		}
		if err := s.store.SetTrackStarred(ctx, canonicalID, starred); err != nil && !errors.Is(err, domain.ErrTrackNotFound) {
			s.writeError(w, r, 0, err.Error())
			return
		}
		if cached, err := s.store.GetLocalCache(ctx, canonicalID); err == nil && cached != nil {
			cached.IsPinned = starred
			_ = s.store.UpsertLocalCache(ctx, *cached)
		}
	}

	for _, rawAlbID := range albumIDs {
		if albID := strings.TrimSpace(rawAlbID); albID != "" {
			if err := s.store.SetAlbumStarred(ctx, albID, starred); err != nil {
				s.writeError(w, r, 0, err.Error())
				return
			}
		}
	}

	if len(artistIDs) > 0 {
		tracks, err := s.store.ListAllTracks(ctx)
		if err != nil {
			s.writeError(w, r, 0, err.Error())
			return
		}
		albumArtists := resolveAlbumArtists(tracks)
		for _, t := range tracks {
			song := trackToChildSongWithAlbumArtist(t, albumArtists[t.ID])
			if slices.Contains(artistIDs, song.ArtistID) {
				_ = s.store.SetTrackStarred(ctx, t.ID, starred)
			}
		}
	}

	s.writeOK(w, r, SubsonicResponse{})
}

func (s *Server) handleGetStarred(w http.ResponseWriter, r *http.Request) {
	ctx := s.ctx(r)
	tracks, err := s.store.ListStarredTracks(ctx)
	if err != nil {
		s.writeError(w, r, 0, err.Error())
		return
	}
	songs := make([]ChildSong, 0, len(tracks))
	for _, t := range tracks {
		songs = append(songs, trackToChildSong(t))
	}

	starredAlbums := make([]ChildSong, 0)
	if starredAlbumMap, albErr := s.store.ListStarredAlbums(ctx); albErr == nil && len(starredAlbumMap) > 0 {
		if allTracks, tErr := s.store.ListAllTracks(ctx); tErr == nil {
			_, _, albums := buildLibraryViews(allTracks)
			for _, alb := range albums {
				if ts, ok := starredAlbumMap[alb.ID]; ok {
					starredAlbums = append(starredAlbums, ChildSong{
						ID:        alb.ID,
						IsDir:     true,
						Title:     alb.Name,
						Album:     alb.Name,
						Artist:    alb.Artist,
						CoverArt:  alb.CoverArt,
						SongCount: alb.SongCount,
						Duration:  alb.Duration,
						Created:   alb.Created,
						AlbumID:   alb.ID,
						ArtistID:  alb.ArtistID,
						Starred:   formatSubsonicTime(ts),
					})
				}
			}
		}
	}

	s.writeOK(w, r, SubsonicResponse{
		Starred: &Starred{
			Artist: make([]IndexArtist, 0),
			Album:  starredAlbums,
			Song:   songs,
		},
	})
}

func (s *Server) handleGetStarred2(w http.ResponseWriter, r *http.Request) {
	ctx := s.ctx(r)
	tracks, err := s.store.ListStarredTracks(ctx)
	if err != nil {
		s.writeError(w, r, 0, err.Error())
		return
	}
	songs := make([]ChildSong, 0, len(tracks))
	for _, t := range tracks {
		songs = append(songs, trackToChildSong(t))
	}

	starredAlbums := make([]AlbumID3, 0)
	if starredAlbumMap, albErr := s.store.ListStarredAlbums(ctx); albErr == nil && len(starredAlbumMap) > 0 {
		if allTracks, tErr := s.store.ListAllTracks(ctx); tErr == nil {
			_, _, albums := buildLibraryViews(allTracks)
			for _, alb := range albums {
				if ts, ok := starredAlbumMap[alb.ID]; ok {
					starredAlbums = append(starredAlbums, AlbumID3{
						ID:        alb.ID,
						Name:      alb.Name,
						Artist:    alb.Artist,
						ArtistID:  alb.ArtistID,
						CoverArt:  alb.CoverArt,
						SongCount: alb.SongCount,
						Duration:  alb.Duration,
						Created:   alb.Created,
						Starred:   formatSubsonicTime(ts),
					})
				}
			}
		}
	}

	s.writeOK(w, r, SubsonicResponse{
		Starred2: &Starred2{
			Artist: make([]ArtistID3, 0),
			Album:  starredAlbums,
			Song:   songs,
		},
	})
}

func (s *Server) hasCoverOnDisk(id string) bool {
	if s.cfg.CoversDir == "" || id == "" {
		return false
	}
	for _, path := range s.coverCacheCandidates(id, id) {
		info, err := os.Stat(path)
		if err == nil && !info.IsDir() && info.Size() > 0 {
			return true
		}
	}
	return false
}

func (s *Server) buildPlaylistSongs(ctx context.Context, pl domain.Playlist, owner string) (PlaylistWithSongs, error) {
	if owner == "" {
		owner = "razhinka"
	}
	entries := make([]ChildSong, 0, len(pl.TrackIDs))
	totalDuration := 0
	coverArt := ""
	if s.hasCoverOnDisk(pl.ID) {
		coverArt = pl.ID
	}
	for _, tid := range pl.TrackIDs {
		t, err := s.store.GetTrackByID(ctx, tid)
		if err != nil {
			continue
		}
		song := trackToChildSong(*t)
		entries = append(entries, song)
		totalDuration += song.Duration
		if coverArt == "" {
			coverArt = song.CoverArt
		}
	}
	ts := formatSubsonicTime(pl.UpdatedAt)
	return PlaylistWithSongs{
		ID:        pl.ID,
		Name:      pl.Name,
		Comment:   pl.Comment,
		Owner:     owner,
		Public:    false,
		SongCount: len(entries),
		Duration:  totalDuration,
		Created:   ts,
		Changed:   ts,
		CoverArt:  coverArt,
		Entry:     entries,
	}, nil
}

func (s *Server) handleGetPlaylists(w http.ResponseWriter, r *http.Request) {
	ctx := s.ctx(r)
	owner := currentSubsonicUser(r)
	pls, err := s.store.ListPlaylists(ctx)
	if err != nil {
		s.writeError(w, r, 0, err.Error())
		return
	}
	summaries := make([]PlaylistSummary, 0, len(pls))
	for _, pl := range pls {
		full, _ := s.buildPlaylistSongs(ctx, pl, owner)
		summaries = append(summaries, PlaylistSummary{
			ID:        full.ID,
			Name:      full.Name,
			Comment:   full.Comment,
			Owner:     full.Owner,
			Public:    full.Public,
			SongCount: full.SongCount,
			Duration:  full.Duration,
			Created:   full.Created,
			Changed:   full.Changed,
			CoverArt:  full.CoverArt,
		})
	}
	s.writeOK(w, r, SubsonicResponse{Playlists: &Playlists{Playlist: summaries}})
}

func (s *Server) handleGetPlaylist(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.FormValue("id"))
	if id == "" {
		s.writeError(w, r, 10, "missing id parameter")
		return
	}
	ctx := s.ctx(r)
	owner := currentSubsonicUser(r)
	pls, err := s.store.ListPlaylists(ctx)
	if err != nil {
		s.writeError(w, r, 0, err.Error())
		return
	}
	for _, pl := range pls {
		if pl.ID == id {
			full, _ := s.buildPlaylistSongs(ctx, pl, owner)
			s.writeOK(w, r, SubsonicResponse{Playlist: &full})
			return
		}
	}
	s.writeError(w, r, 70, "playlist not found")
}

func (s *Server) handleCreatePlaylist(w http.ResponseWriter, r *http.Request) {
	ctx := s.ctx(r)
	id := strings.TrimSpace(r.FormValue("playlistId"))
	name := strings.TrimSpace(r.FormValue("name"))
	if id == "" {
		id = "pl_" + uuid.NewString()[:8]
	}
	if name == "" {
		name = "Untitled Playlist"
	}

	trackIDs := make([]string, 0, len(r.Form["songId"]))
	for _, rawID := range r.Form["songId"] {
		trackIDs = append(trackIDs, s.resolveCanonicalID(strings.TrimSpace(rawID)))
	}

	pl := domain.Playlist{
		ID:        id,
		Name:      name,
		TrackIDs:  trackIDs,
		UpdatedAt: time.Now().UTC(),
	}
	if err := s.store.UpsertPlaylist(ctx, pl); err != nil {
		s.writeError(w, r, 0, err.Error())
		return
	}
	full, _ := s.buildPlaylistSongs(ctx, pl, currentSubsonicUser(r))
	s.writeOK(w, r, SubsonicResponse{Playlist: &full})
}

func (s *Server) handleUpdatePlaylist(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.FormValue("playlistId"))
	if id == "" {
		s.writeError(w, r, 10, "missing playlistId parameter")
		return
	}
	ctx := s.ctx(r)
	pls, err := s.store.ListPlaylists(ctx)
	if err != nil {
		s.writeError(w, r, 0, err.Error())
		return
	}
	var found *domain.Playlist
	for i := range pls {
		if pls[i].ID == id {
			found = &pls[i]
			break
		}
	}
	if found == nil {
		s.writeError(w, r, 70, "playlist not found")
		return
	}

	if name := strings.TrimSpace(r.FormValue("name")); name != "" {
		found.Name = name
	}
	if comment := r.FormValue("comment"); comment != "" {
		found.Comment = comment
	}

	removeIdx := make(map[int]struct{})
	for _, idxStr := range r.Form["songIndexToRemove"] {
		if idx, convErr := strconv.Atoi(idxStr); convErr == nil {
			removeIdx[idx] = struct{}{}
		}
	}
	if len(removeIdx) > 0 {
		filtered := make([]string, 0, len(found.TrackIDs))
		for i, tid := range found.TrackIDs {
			if _, skip := removeIdx[i]; !skip {
				filtered = append(filtered, tid)
			}
		}
		found.TrackIDs = filtered
	}

	for _, rawID := range r.Form["songIdToAdd"] {
		found.TrackIDs = append(found.TrackIDs, s.resolveCanonicalID(strings.TrimSpace(rawID)))
	}
	found.UpdatedAt = time.Now().UTC()

	if err := s.store.UpsertPlaylist(ctx, *found); err != nil {
		s.writeError(w, r, 0, err.Error())
		return
	}
	s.writeOK(w, r, SubsonicResponse{})
}

func (s *Server) handleDeletePlaylist(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.FormValue("id"))
	if id == "" {
		s.writeError(w, r, 10, "missing id parameter")
		return
	}
	if err := s.store.DeletePlaylist(s.ctx(r), id); err != nil {
		s.writeError(w, r, 0, err.Error())
		return
	}
	s.writeOK(w, r, SubsonicResponse{})
}

func (s *Server) handleScrobble(w http.ResponseWriter, r *http.Request) {
	submission := r.FormValue("submission")
	if submission == "false" {
		s.writeOK(w, r, SubsonicResponse{})
		return
	}
	ids := r.Form["id"]
	if len(ids) == 0 {
		s.writeOK(w, r, SubsonicResponse{})
		return
	}

	deviceID := strings.TrimSpace(r.FormValue("c"))
	if deviceID == "" {
		deviceID = "subsonic-client"
	}

	events := make([]domain.PlayEvent, 0, len(ids))
	now := time.Now().UTC()
	for _, rawID := range ids {
		tid := s.resolveCanonicalID(strings.TrimSpace(rawID))
		if tid == "" {
			continue
		}
		events = append(events, domain.PlayEvent{
			EventID:    uuid.NewString(),
			DeviceID:   deviceID,
			TrackID:    tid,
			EventType:  domain.EventFullListen,
			Weight:     domain.EventFullListen.DefaultWeight(),
			OccurredAt: now,
		})
	}
	if len(events) > 0 {
		_, _ = s.store.InsertPlayEvents(s.ctx(r), events)
	}
	s.writeOK(w, r, SubsonicResponse{})
}

func moveFile(src, dst string) error {
	if src == dst {
		return nil
	}
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	out, err := os.Create(dst)
	if err != nil {
		_ = in.Close()
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = in.Close()
		_ = os.Remove(dst)
		return err
	}
	_ = out.Close()
	_ = in.Close()
	_ = os.Remove(src)
	return nil
}

func writeReaderToFile(r io.Reader, dst string) error {
	var buf bytes.Buffer
	if _, err := io.Copy(&buf, r); err != nil {
		return err
	}
	return os.WriteFile(dst, buf.Bytes(), 0o644)
}
