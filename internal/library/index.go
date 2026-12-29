package library

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strings"

	"razhintify/internal/domain"
)

// ArtistRef is a canonical artist reference with a stable ID and display name.
type ArtistRef struct {
	ID   string
	Name string
}

// TrackEntry holds a track along with its resolved album and artist graph metadata.
type TrackEntry struct {
	Track              domain.Track
	AlbumName          string
	AlbumID            string
	DisplayAlbumArtist string
	AlbumArtists       []ArtistRef
	TrackArtists       []ArtistRef
	IsSingles          bool
}

// Album represents a resolved album containing one or more TrackEntry items.
type Album struct {
	ID            string
	Name          string
	DisplayArtist string
	ArtistID      string
	Artists       []ArtistRef
	CoverTrackID  string
	DurationSec   int
	Tracks        []TrackEntry
}

// Artist represents a canonical artist in the library graph.
type Artist struct {
	ID           string
	Name         string
	CoverTrackID string
	AlbumCount   int
}

// Index is a globally consistent snapshot of artists, albums, and tracks
// built from the full library. Every ArtistID, Artists[].ID, AlbumArtists[].ID,
// and AlbumID emitted inside TracksByID is guaranteed to exist in ArtistsByID / AlbumsByID.
type Index struct {
	Artists         []Artist
	ArtistsByID     map[string]Artist
	ArtistAlbums    map[string][]Album
	ArtistOwnAlbums map[string][]Album
	ArtistAppearsOn map[string][]Album
	ArtistTracks    map[string][]TrackEntry
	Albums          []Album
	AlbumsByID      map[string]Album
	TracksByID      map[string]TrackEntry
}

// MakeArtistID returns the canonical artist ID for an artist name.
func MakeArtistID(artist string) string {
	norm := strings.ToLower(strings.TrimSpace(artist))
	if norm == "" {
		norm = "unknown artist"
	}
	sum := sha256.Sum256([]byte("artist::" + norm))
	return "art_" + hex.EncodeToString(sum[:8])
}

// MakeAlbumID returns the canonical album ID for an artist and album title.
func MakeAlbumID(artist, album string) string {
	normArtist := strings.ToLower(strings.TrimSpace(artist))
	normAlbum := strings.ToLower(strings.TrimSpace(album))
	if normAlbum == "" {
		return ""
	}
	sum := sha256.Sum256([]byte("album::" + normArtist + "::" + normAlbum))
	return "alb_" + hex.EncodeToString(sum[:8])
}

// BuildIndex constructs a referentially-consistent library graph.
// Featured artists are registered as full artists and linked to albums they appear on.
func BuildIndex(tracks []domain.Track, extraExceptions []string) *Index {
	// 1. Parse artists per track and compute canonical casing across the library.
	type parsedTrack struct {
		track   domain.Track
		artists []string
	}
	parsed := make([]parsedTrack, len(tracks))
	casingCounts := make(map[string]map[string]int)

	recordCasing := func(name string) {
		k := strings.ToLower(strings.TrimSpace(name))
		if k == "" {
			return
		}
		if casingCounts[k] == nil {
			casingCounts[k] = make(map[string]int)
		}
		casingCounts[k][strings.TrimSpace(name)]++
	}

	for i, t := range tracks {
		arts := domain.TrackArtists(t, extraExceptions)
		parsed[i] = parsedTrack{track: t, artists: arts}
		for _, a := range arts {
			recordCasing(a)
		}
		if aa := strings.TrimSpace(t.AlbumArtist); aa != "" {
			for _, a := range domain.ParseArtists(aa, extraExceptions) {
				recordCasing(a)
			}
		}
	}

	canonName := make(map[string]string, len(casingCounts))
	for k, variants := range casingCounts {
		best := ""
		bestScore := -1
		for v, cnt := range variants {
			// Prefer higher frequency; break ties toward mixed/upper casing over all-lowercase.
			hasUpper := v != strings.ToLower(v)
			score := cnt * 10
			if hasUpper {
				score += 1
			}
			if score > bestScore || (score == bestScore && v < best) {
				best = v
				bestScore = score
			}
		}
		canonName[k] = best
	}

	canon := func(name string) string {
		trimmed := strings.TrimSpace(name)
		if trimmed == "" {
			return "Unknown Artist"
		}
		if c, ok := canonName[strings.ToLower(trimmed)]; ok {
			return c
		}
		return trimmed
	}

	makeRefs := func(names []string) []ArtistRef {
		refs := make([]ArtistRef, 0, len(names))
		seen := make(map[string]struct{}, len(names))
		for _, n := range names {
			cn := canon(n)
			id := MakeArtistID(cn)
			if _, dup := seen[id]; dup {
				continue
			}
			seen[id] = struct{}{}
			refs = append(refs, ArtistRef{ID: id, Name: cn})
		}
		return refs
	}

	// 2. Determine (albumName, albumID, displayAlbumArtist, albumArtists) for each track.
	type trackAlbumMeta struct {
		albumName          string
		albumID            string
		displayAlbumArtist string
		albumArtistRefs    []ArtistRef
		isSingles          bool
	}
	metaByIdx := make([]trackAlbumMeta, len(parsed))
	autoByAlbum := make(map[string][]int) // lower(album) -> indices in parsed

	for i, pt := range parsed {
		alb := strings.TrimSpace(pt.track.Album)
		if alb == "" {
			primary := canon(pt.artists[0])
			primaryID := MakeArtistID(primary)
			metaByIdx[i] = trackAlbumMeta{
				albumName:          "Singles",
				albumID:            "alb_singles_" + strings.TrimPrefix(primaryID, "art_"),
				displayAlbumArtist: primary,
				albumArtistRefs:    []ArtistRef{{ID: primaryID, Name: primary}},
				isSingles:          true,
			}
			continue
		}

		if aa := strings.TrimSpace(pt.track.AlbumArtist); aa != "" {
			aaParts := domain.ParseArtists(aa, extraExceptions)
			if len(aaParts) == 0 {
				aaParts = []string{aa}
			}
			metaByIdx[i] = trackAlbumMeta{
				albumName:          alb,
				albumID:            MakeAlbumID(aa, alb),
				displayAlbumArtist: aa,
				albumArtistRefs:    makeRefs(aaParts),
			}
			continue
		}

		albKey := strings.ToLower(alb)
		autoByAlbum[albKey] = append(autoByAlbum[albKey], i)
	}

	// 3. For tracks without explicit AlbumArtist, group each album title into
	// connected components by shared parsed artists so homonym albums never collide.
	for _, idxs := range autoByAlbum {
		n := len(idxs)
		parent := make([]int, n)
		for i := range parent {
			parent[i] = i
		}
		var find func(int) int
		find = func(x int) int {
			for parent[x] != x {
				parent[x] = parent[parent[x]]
				x = parent[x]
			}
			return x
		}
		union := func(a, b int) {
			ra, rb := find(a), find(b)
			if ra != rb {
				parent[rb] = ra
			}
		}

		ownerByArtist := make(map[string]int)
		for pos, ti := range idxs {
			for _, a := range parsed[ti].artists {
				k := strings.ToLower(strings.TrimSpace(a))
				if k == "" {
					continue
				}
				if prev, exists := ownerByArtist[k]; exists {
					union(prev, pos)
				} else {
					ownerByArtist[k] = pos
				}
			}
		}

		comps := make(map[int][]int)
		for pos, ti := range idxs {
			root := find(pos)
			comps[root] = append(comps[root], ti)
		}

		for _, comp := range comps {
			total := len(comp)
			tokCounts := make(map[string]int)
			soloCounts := make(map[string]int)
			order := make([]string, 0)
			seenOrder := make(map[string]struct{})

			for _, ti := range comp {
				arts := parsed[ti].artists
				if len(arts) == 1 {
					k := strings.ToLower(arts[0])
					soloCounts[k]++
				}
				seenInTrack := make(map[string]struct{}, len(arts))
				for _, a := range arts {
					k := strings.ToLower(a)
					if _, dup := seenInTrack[k]; dup {
						continue
					}
					seenInTrack[k] = struct{}{}
					tokCounts[k]++
					if _, ok := seenOrder[k]; !ok {
						seenOrder[k] = struct{}{}
						order = append(order, k)
					}
				}
			}

			// Collect artists appearing in 100% of tracks in the component.
			var allShared []string
			for _, k := range order {
				if tokCounts[k] == total {
					allShared = append(allShared, canonName[k])
				}
			}

			var aaRefs []ArtistRef
			var displayAA string
			if len(allShared) > 1 {
				// Joint album (e.g. BANDANA I by Big Baby Tape, kizaru).
				aaRefs = makeRefs(allShared)
				displayAA = strings.TrimSpace(parsed[comp[0]].track.Artist)
				if displayAA == "" {
					displayAA = domain.FormatDisplayArtist(allShared)
				}
			} else {
				bestKey := ""
				bestScore := 0
				for _, k := range order {
					cnt := tokCounts[k]
					if cnt*2 <= total {
						continue
					}
					score := cnt*1000 + soloCounts[k]
					if score > bestScore {
						bestScore = score
						bestKey = k
					}
				}
				if bestKey != "" {
					chosen := canonName[bestKey]
					aaRefs = makeRefs([]string{chosen})
					displayAA = chosen
				} else {
					chosen := canon(parsed[comp[0]].artists[0])
					aaRefs = makeRefs([]string{chosen})
					displayAA = chosen
				}
			}

			albName := strings.TrimSpace(parsed[comp[0]].track.Album)
			albID := MakeAlbumID(displayAA, albName)
			for _, ti := range comp {
				metaByIdx[ti] = trackAlbumMeta{
					albumName:          albName,
					albumID:            albID,
					displayAlbumArtist: displayAA,
					albumArtistRefs:    aaRefs,
				}
			}
		}
	}

	// 4. Populate ArtistsByID, AlbumsByID, ArtistAlbums, and TracksByID.
	artistMap := make(map[string]*Artist)
	artistAlbumSet := make(map[string]map[string]struct{})
	artistOwnAlbumSet := make(map[string]map[string]struct{})
	artistAppearsOnSet := make(map[string]map[string]struct{})
	artistTrackMap := make(map[string][]TrackEntry)
	albumMap := make(map[string]*Album)
	tracksByID := make(map[string]TrackEntry, len(parsed))

	ensureArtist := func(ref ArtistRef, coverTrackID string) {
		if existing, ok := artistMap[ref.ID]; ok {
			if existing.CoverTrackID == "" && coverTrackID != "" {
				existing.CoverTrackID = coverTrackID
			}
			return
		}
		artistMap[ref.ID] = &Artist{
			ID:           ref.ID,
			Name:         ref.Name,
			CoverTrackID: coverTrackID,
		}
		artistAlbumSet[ref.ID] = make(map[string]struct{})
		artistOwnAlbumSet[ref.ID] = make(map[string]struct{})
		artistAppearsOnSet[ref.ID] = make(map[string]struct{})
	}

	for i, pt := range parsed {
		t := pt.track
		meta := metaByIdx[i]

		trackArtistRefs := makeRefs(pt.artists)
		if len(trackArtistRefs) == 0 {
			trackArtistRefs = meta.albumArtistRefs
		}

		entry := TrackEntry{
			Track:              t,
			AlbumName:          meta.albumName,
			AlbumID:            meta.albumID,
			DisplayAlbumArtist: meta.displayAlbumArtist,
			AlbumArtists:       meta.albumArtistRefs,
			TrackArtists:       trackArtistRefs,
			IsSingles:          meta.isSingles,
		}
		tracksByID[t.ID] = entry

		alb, ok := albumMap[meta.albumID]
		if !ok {
			alb = &Album{
				ID:            meta.albumID,
				Name:          meta.albumName,
				DisplayArtist: meta.displayAlbumArtist,
				ArtistID:      meta.albumArtistRefs[0].ID,
				Artists:       meta.albumArtistRefs,
				CoverTrackID:  t.ID,
				Tracks:        make([]TrackEntry, 0),
			}
			albumMap[meta.albumID] = alb
		} else if len(trackArtistRefs) == 1 && strings.EqualFold(trackArtistRefs[0].Name, meta.displayAlbumArtist) {
			alb.CoverTrackID = t.ID
		}
		alb.Tracks = append(alb.Tracks, entry)
		alb.DurationSec += t.DurationSec

		// Register EVERY albumArtist AND trackArtist (including featured guests).
		aaIDSet := make(map[string]struct{}, len(meta.albumArtistRefs))
		for _, ref := range meta.albumArtistRefs {
			ensureArtist(ref, t.ID)
			aaIDSet[ref.ID] = struct{}{}
			artistAlbumSet[ref.ID][meta.albumID] = struct{}{}
			artistOwnAlbumSet[ref.ID][meta.albumID] = struct{}{}
		}
		seenTrackArt := make(map[string]struct{}, len(trackArtistRefs))
		for _, ref := range trackArtistRefs {
			ensureArtist(ref, t.ID)
			artistAlbumSet[ref.ID][meta.albumID] = struct{}{}
			if _, isOwn := aaIDSet[ref.ID]; !isOwn {
				artistAppearsOnSet[ref.ID][meta.albumID] = struct{}{}
			}
			if _, dup := seenTrackArt[ref.ID]; !dup {
				seenTrackArt[ref.ID] = struct{}{}
				artistTrackMap[ref.ID] = append(artistTrackMap[ref.ID], entry)
			}
		}
	}

	albums := make([]Album, 0, len(albumMap))
	albumsByID := make(map[string]Album, len(albumMap))
	artistAlbums := make(map[string][]Album, len(artistMap))
	artistOwnAlbums := make(map[string][]Album, len(artistMap))
	artistAppearsOn := make(map[string][]Album, len(artistMap))
	artistTracks := make(map[string][]TrackEntry, len(artistMap))

	for _, alb := range albumMap {
		sort.Slice(alb.Tracks, func(i, j int) bool {
			if alb.Tracks[i].Track.TrackNumber != alb.Tracks[j].Track.TrackNumber {
				return alb.Tracks[i].Track.TrackNumber < alb.Tracks[j].Track.TrackNumber
			}
			return strings.ToLower(alb.Tracks[i].Track.Title) < strings.ToLower(alb.Tracks[j].Track.Title)
		})
		albums = append(albums, *alb)
		albumsByID[alb.ID] = *alb
	}
	sort.Slice(albums, func(i, j int) bool {
		return strings.ToLower(albums[i].Name) < strings.ToLower(albums[j].Name)
	})

	buildAlbumSlice := func(set map[string]struct{}) []Album {
		if len(set) == 0 {
			return nil
		}
		albs := make([]Album, 0, len(set))
		for albID := range set {
			alb := albumsByID[albID]
			albs = append(albs, Album{
				ID:            alb.ID,
				Name:          alb.Name,
				DisplayArtist: alb.DisplayArtist,
				ArtistID:      alb.ArtistID,
				Artists:       alb.Artists,
				CoverTrackID:  alb.CoverTrackID,
				DurationSec:   alb.DurationSec,
				Tracks:        alb.Tracks,
			})
		}
		sort.Slice(albs, func(i, j int) bool {
			return strings.ToLower(albs[i].Name) < strings.ToLower(albs[j].Name)
		})
		return albs
	}

	artists := make([]Artist, 0, len(artistMap))
	artistsByID := make(map[string]Artist, len(artistMap))
	for artID, a := range artistMap {
		albSet := artistAlbumSet[artID]
		ownSet := artistOwnAlbumSet[artID]
		appSet := artistAppearsOnSet[artID]
		for ownID := range ownSet {
			delete(appSet, ownID)
		}

		a.AlbumCount = len(albSet)
		artistAlbums[artID] = buildAlbumSlice(albSet)
		artistOwnAlbums[artID] = buildAlbumSlice(ownSet)
		artistAppearsOn[artID] = buildAlbumSlice(appSet)

		tList := artistTrackMap[artID]
		if len(tList) > 0 {
			sort.Slice(tList, func(i, j int) bool {
				ai, aj := strings.ToLower(tList[i].AlbumName), strings.ToLower(tList[j].AlbumName)
				if ai != aj {
					return ai < aj
				}
				if tList[i].Track.TrackNumber != tList[j].Track.TrackNumber {
					return tList[i].Track.TrackNumber < tList[j].Track.TrackNumber
				}
				return strings.ToLower(tList[i].Track.Title) < strings.ToLower(tList[j].Track.Title)
			})
			artistTracks[artID] = tList
		}

		artists = append(artists, *a)
		artistsByID[artID] = *a
	}
	sort.Slice(artists, func(i, j int) bool {
		return strings.ToLower(artists[i].Name) < strings.ToLower(artists[j].Name)
	})

	return &Index{
		Artists:         artists,
		ArtistsByID:     artistsByID,
		ArtistAlbums:    artistAlbums,
		ArtistOwnAlbums: artistOwnAlbums,
		ArtistAppearsOn: artistAppearsOn,
		ArtistTracks:    artistTracks,
		Albums:          albums,
		AlbumsByID:      albumsByID,
		TracksByID:      tracksByID,
	}
}
