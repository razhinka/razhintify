package resolver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestDiscoverAlbumsAndFetchDetails(t *testing.T) {
	dzSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/search/album":
			_, _ = w.Write([]byte(`{"data":[{"id":101,"title":"Demon Days","nb_tracks":15,"cover_xl":"https://dz/xl.jpg","artist":{"name":"Gorillaz"}}]}`))
		case "/album/101":
			_, _ = w.Write([]byte(`{
				"id":101,"title":"Demon Days","release_date":"2005-05-23","cover_xl":"https://dz/xl.jpg",
				"artist":{"name":"Gorillaz"},
				"genres":{"data":[{"name":"Alternative"}]},
				"tracks":{"data":[
					{"title":"Intro","duration":63,"track_position":1,"artist":{"name":"Gorillaz"}},
					{"title":"DARE","duration":244,"track_position":13,"artist":{"name":"Gorillaz"},"contributors":[{"name":"Gorillaz"},{"name":"Shaun Ryder"}]}
				]}
			}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer dzSrv.Close()

	itSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/search":
			_, _ = w.Write([]byte(`{"results":[
				{"collectionId":201,"collectionName":"Demon Days","artistName":"Gorillaz","trackCount":15,"releaseDate":"2005-05-23T07:00:00Z","artworkUrl100":"https://it/100x100bb.jpg"},
				{"collectionId":202,"collectionName":"большие дети","artistName":"пазнякс","trackCount":15,"releaseDate":"2024-01-01T00:00:00Z","artworkUrl100":"https://it/bd_100x100bb.jpg"}
			]}`))
		case "/lookup":
			_, _ = w.Write([]byte(`{"results":[
				{"wrapperType":"collection","collectionName":"большие дети","artistName":"пазнякс","releaseDate":"2024-01-01T00:00:00Z","primaryGenreName":"Hip-Hop/Rap","artworkUrl100":"https://it/bd_100x100bb.jpg"},
				{"wrapperType":"track","trackName":"59 флоу","trackNumber":1,"artistName":"пазнякс, xxxsanek, Слава КПСС","trackTimeMillis":182000}
			]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer itSrv.Close()

	origDZ, origIT := deezerAPIBase, itunesAPIBase
	deezerAPIBase, itunesAPIBase = dzSrv.URL, itSrv.URL
	defer func() { deezerAPIBase, itunesAPIBase = origDZ, origIT }()

	ctx := context.Background()
	sums, err := DiscoverAlbums(ctx, nil, "Gorillaz", 10)
	if err != nil {
		t.Fatalf("DiscoverAlbums: %v", err)
	}
	// Demon Days should be deduplicated (Deezer kept), большие дети kept from iTunes -> 2 total.
	if len(sums) != 2 || sums[0].Provider != "deezer" || sums[1].Provider != "itunes" {
		t.Fatalf("unexpected summaries: %+v", sums)
	}
	if sums[1].CoverURL != "https://it/bd_600x600bb.jpg" {
		t.Fatalf("expected upscaled iTunes cover, got %q", sums[1].CoverURL)
	}

	dzDet, err := FetchAlbumDetails(ctx, nil, "deezer", "101")
	if err != nil {
		t.Fatalf("FetchAlbumDetails(deezer): %v", err)
	}
	if dzDet.Year != 2005 || dzDet.Genre != "Alternative" || len(dzDet.Tracks) != 2 {
		t.Fatalf("unexpected deezer details: %+v", dzDet)
	}
	if dzDet.Tracks[1].Artist != "Gorillaz, Shaun Ryder" {
		t.Fatalf("expected contributors joined, got %q", dzDet.Tracks[1].Artist)
	}

	itDet, err := FetchAlbumDetails(ctx, nil, "itunes", "202")
	if err != nil {
		t.Fatalf("FetchAlbumDetails(itunes): %v", err)
	}
	if itDet.Year != 2024 || itDet.Genre != "Hip-Hop/Rap" || len(itDet.Tracks) != 1 || itDet.Tracks[0].DurationSec != 182 {
		t.Fatalf("unexpected itunes details: %+v", itDet)
	}
}

func TestParseChaptersFromDescription(t *testing.T) {
	desc := `
Tracklist:
0:00 Intro
01:03 - Last Living Souls
[04:18] Kids with Guns (feat. Neneh Cherry)
1:00:00 Outro
`
	chs := ParseChaptersFromDescription(desc, 3800)
	if len(chs) != 4 {
		t.Fatalf("expected 4 chapters, got %d: %+v", len(chs), chs)
	}
	if chs[0].Title != "Intro" || chs[0].StartSec != 0 || chs[0].EndSec != 63 {
		t.Fatalf("unexpected ch[0]: %+v", chs[0])
	}
	if chs[1].Title != "Last Living Souls" || chs[1].StartSec != 63 || chs[1].EndSec != 258 {
		t.Fatalf("unexpected ch[1]: %+v", chs[1])
	}
	if chs[2].Title != "Kids with Guns (feat. Neneh Cherry)" || chs[2].StartSec != 258 || chs[2].EndSec != 3600 {
		t.Fatalf("unexpected ch[2]: %+v", chs[2])
	}
	if chs[3].Title != "Outro" || chs[3].StartSec != 3600 || chs[3].EndSec != 3800 || chs[3].DurationSec != 200 {
		t.Fatalf("unexpected ch[3]: %+v", chs[3])
	}
}
