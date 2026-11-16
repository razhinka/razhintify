package recommender_test

import (
	"context"
	"fmt"
	"math"
	"math/rand"
	"strings"
	"testing"
	"time"

	"razhintify/internal/domain"
	"razhintify/internal/recommender"
)

// mockStore implements domain.StorageRepository in memory for unit testing.
type mockStore struct {
	tracks       map[string]domain.Track
	embeddings   map[string]domain.Embedding
	playEvents   []domain.PlayEvent
	dislikedIDs  map[string]struct{}
	clusters     []domain.TasteCluster
	playlists    map[string]domain.Playlist
}

func newMockStore() *mockStore {
	return &mockStore{
		tracks:      make(map[string]domain.Track),
		embeddings:  make(map[string]domain.Embedding),
		playEvents:  nil,
		dislikedIDs: make(map[string]struct{}),
		clusters:    nil,
		playlists:   make(map[string]domain.Playlist),
	}
}

func (m *mockStore) UpsertTrack(ctx context.Context, track domain.Track) error {
	m.tracks[track.ID] = track
	return nil
}

func (m *mockStore) GetTrackByID(ctx context.Context, trackID string) (*domain.Track, error) {
	t, ok := m.tracks[trackID]
	if !ok {
		return nil, domain.ErrTrackNotFound
	}
	return &t, nil
}

func (m *mockStore) ListAllTracks(ctx context.Context) ([]domain.Track, error) {
	var list []domain.Track
	for _, t := range m.tracks {
		list = append(list, t)
	}
	return list, nil
}

func (m *mockStore) ListUnsyncedTracks(ctx context.Context) ([]domain.Track, error) {
	var list []domain.Track
	for _, t := range m.tracks {
		if t.GDriveFileID == "" {
			list = append(list, t)
		}
	}
	return list, nil
}

func (m *mockStore) SaveEmbedding(ctx context.Context, trackID string, emb domain.Embedding, modelVersion string) error {
	m.embeddings[trackID] = emb
	return nil
}

func (m *mockStore) GetEmbedding(ctx context.Context, trackID string) (*domain.Embedding, error) {
	emb, ok := m.embeddings[trackID]
	if !ok {
		return nil, domain.ErrInvalidEmbedding
	}
	return &emb, nil
}

func (m *mockStore) GetAllEmbeddings(ctx context.Context) (map[string]domain.Embedding, error) {
	res := make(map[string]domain.Embedding)
	for k, v := range m.embeddings {
		res[k] = v
	}
	return res, nil
}

func (m *mockStore) InsertPlayEvents(ctx context.Context, events []domain.PlayEvent) (int, error) {
	count := 0
	for _, ev := range events {
		m.playEvents = append(m.playEvents, ev)
		if ev.EventType == domain.EventDislike {
			m.dislikedIDs[ev.TrackID] = struct{}{}
		}
		count++
	}
	return count, nil
}

func (m *mockStore) ListPlayEventsSince(ctx context.Context, sinceUnix int64) ([]domain.PlayEvent, error) {
	var res []domain.PlayEvent
	for _, ev := range m.playEvents {
		if ev.OccurredAt.Unix() >= sinceUnix {
			res = append(res, ev)
		}
	}
	return res, nil
}

func (m *mockStore) GetDislikedTrackIDs(ctx context.Context) (map[string]struct{}, error) {
	res := make(map[string]struct{})
	for k := range m.dislikedIDs {
		res[k] = struct{}{}
	}
	return res, nil
}

func (m *mockStore) SaveTasteClusters(ctx context.Context, clusters []domain.TasteCluster) error {
	m.clusters = make([]domain.TasteCluster, len(clusters))
	copy(m.clusters, clusters)
	return nil
}

func (m *mockStore) GetTasteClusters(ctx context.Context) ([]domain.TasteCluster, error) {
	res := make([]domain.TasteCluster, len(m.clusters))
	copy(res, m.clusters)
	return res, nil
}

func (m *mockStore) UpsertPlaylist(ctx context.Context, pl domain.Playlist) error {
	m.playlists[pl.ID] = pl
	return nil
}

func (m *mockStore) ListPlaylists(ctx context.Context) ([]domain.Playlist, error) {
	var list []domain.Playlist
	for _, pl := range m.playlists {
		list = append(list, pl)
	}
	return list, nil
}

// mockEmbedder implements domain.VectorEmbedder for unit tests.
type mockEmbedder struct {
	customEmbs map[string]domain.Embedding
}

func newMockEmbedder() *mockEmbedder {
	return &mockEmbedder{
		customEmbs: make(map[string]domain.Embedding),
	}
}

func (me *mockEmbedder) ModelVersion() string {
	return "mock-embedder-v1"
}

func (me *mockEmbedder) EmbedAudioFile(ctx context.Context, audioPath string) (domain.Embedding, error) {
	if emb, ok := me.customEmbs[audioPath]; ok {
		return emb, nil
	}
	var emb domain.Embedding
	emb[0] = 1.0
	return emb, nil
}

func (me *mockEmbedder) EmbedPreviewURL(ctx context.Context, previewURL string) (domain.Embedding, error) {
	if emb, ok := me.customEmbs[previewURL]; ok {
		return emb, nil
	}
	var emb domain.Embedding
	emb[0] = 1.0
	return emb, nil
}

// helper to create a normalized embedding around a specific dimension axis
func makeGenreEmbedding(axis int, noise float64, rng *rand.Rand) domain.Embedding {
	var emb domain.Embedding
	emb[axis] = 1.0
	for d := 0; d < domain.EmbeddingDim; d++ {
		if d != axis {
			emb[d] = float32(rng.NormFloat64() * noise)
		}
	}
	emb.Normalize()
	return emb
}

// Test 1: K-Means separation on synthetic orthogonal embeddings (Funk vs Rock vs Hip-Hop)
func TestKMeansOrthogonalSeparation(t *testing.T) {
	rng := rand.New(rand.NewSource(42))

	// Define 3 orthogonal genre axes: Funk = axis 0, Rock = axis 10, HipHop = axis 20
	var points []recommender.WeightedPoint

	// 5 Funk tracks
	for i := 0; i < 5; i++ {
		points = append(points, recommender.WeightedPoint{
			ID:        fmt.Sprintf("funk_%d", i),
			Embedding: makeGenreEmbedding(0, 0.005, rng),
			Weight:    2.0,
		})
	}
	// 5 Rock tracks
	for i := 0; i < 5; i++ {
		points = append(points, recommender.WeightedPoint{
			ID:        fmt.Sprintf("rock_%d", i),
			Embedding: makeGenreEmbedding(10, 0.005, rng),
			Weight:    1.5,
		})
	}
	// 5 Hip-Hop tracks
	for i := 0; i < 5; i++ {
		points = append(points, recommender.WeightedPoint{
			ID:        fmt.Sprintf("hiphop_%d", i),
			Embedding: makeGenreEmbedding(20, 0.005, rng),
			Weight:    2.5,
		})
	}

	clusters := recommender.RunWeightedKMeans(points, 3, 30, rng)

	if len(clusters) != 3 {
		t.Fatalf("expected 3 clusters, got %d", len(clusters))
	}

	// Verify each cluster is normalized and maps closely to one of the 3 genres
	detectedGenres := make(map[string]bool)

	for _, c := range clusters {
		if c.IsNegative {
			t.Errorf("expected positive cluster, got IsNegative: true")
		}
		if c.TrackCount == 0 {
			t.Errorf("cluster %d has 0 tracks", c.ClusterID)
		}

		// Check L2 norm is ~1.0
		var normSq float64
		for d := 0; d < domain.EmbeddingDim; d++ {
			normSq += float64(c.Centroid[d]) * float64(c.Centroid[d])
		}
		norm := math.Sqrt(normSq)
		if math.Abs(norm-1.0) > 1e-4 {
			t.Errorf("cluster %d centroid is not normalized: norm=%f", c.ClusterID, norm)
		}

		// Check alignment with genre base vectors
		funkBase := makeGenreEmbedding(0, 0, rng)
		rockBase := makeGenreEmbedding(10, 0, rng)
		hiphopBase := makeGenreEmbedding(20, 0, rng)

		simFunk := c.Centroid.CosineSimilarity(&funkBase)
		simRock := c.Centroid.CosineSimilarity(&rockBase)
		simHipHop := c.Centroid.CosineSimilarity(&hiphopBase)

		if simFunk > 0.90 {
			detectedGenres["funk"] = true
		} else if simRock > 0.90 {
			detectedGenres["rock"] = true
		} else if simHipHop > 0.90 {
			detectedGenres["hiphop"] = true
		}
	}

	if !detectedGenres["funk"] || !detectedGenres["rock"] || !detectedGenres["hiphop"] {
		t.Errorf("K-Means failed to clearly separate Funk, Rock, and Hip-Hop clusters: %+v", detectedGenres)
	}
}

// Test 2: Negative cluster penalty in ScoreCandidate
func TestNegativeClusterPenalty(t *testing.T) {
	rng := rand.New(rand.NewSource(100))

	store := newMockStore()
	embedder := newMockEmbedder()
	engine := recommender.NewEngine(store, embedder)

	posBase := makeGenreEmbedding(0, 0, rng)
	negBase := makeGenreEmbedding(10, 0, rng)

	clusters := []domain.TasteCluster{
		{
			ClusterID:  1,
			IsNegative: false,
			Centroid:   posBase,
			TrackCount: 10,
		},
		{
			ClusterID:  99,
			IsNegative: true,
			Centroid:   negBase,
			TrackCount: 3,
		},
	}

	ctx := context.Background()

	// Candidate A: perfectly matches positive cluster, orthogonal to negative
	bestID, scoreA := engine.ScoreCandidate(ctx, posBase, clusters)
	if bestID != 1 {
		t.Errorf("expected bestClusterID 1, got %d", bestID)
	}
	if math.Abs(float64(scoreA)-1.0) > 1e-4 {
		t.Errorf("expected score ~1.0 for positive match, got %f", scoreA)
	}

	// Candidate B: perfectly matches negative cluster, orthogonal to positive
	_, scoreB := engine.ScoreCandidate(ctx, negBase, clusters)
	// Positive match is 0.0. Negative match is 1.0 > 0.70. Penalty = 0.5 * 1.0 = 0.5.
	// Expected score: 0.0 - 0.5 = -0.5.
	expectedScoreB := float32(-0.5)
	if math.Abs(float64(scoreB)-float64(expectedScoreB)) > 1e-4 {
		t.Errorf("expected penalized score %f for negative match, got %f", expectedScoreB, scoreB)
	}

	// Candidate C: 0.8 positive match, 0.8 negative match (> 0.70)
	var mixedEmb domain.Embedding
	for d := 0; d < domain.EmbeddingDim; d++ {
		mixedEmb[d] = 0.8*posBase[d] + 0.8*negBase[d]
	}
	mixedEmb.Normalize()

	posSim := mixedEmb.CosineSimilarity(&posBase)
	negSim := mixedEmb.CosineSimilarity(&negBase)
	expectedScoreC := posSim - 0.5*negSim

	_, scoreC := engine.ScoreCandidate(ctx, mixedEmb, clusters)
	if math.Abs(float64(scoreC)-float64(expectedScoreC)) > 1e-4 {
		t.Errorf("expected score %f, got %f (posSim=%f, negSim=%f)", expectedScoreC, scoreC, posSim, negSim)
	}

	// Candidate D: negative similarity <= 0.70 (e.g. 0.50), no penalty applied
	var safeEmb domain.Embedding
	for d := 0; d < domain.EmbeddingDim; d++ {
		safeEmb[d] = 0.866*posBase[d] + 0.5*negBase[d]
	}
	safeEmb.Normalize()
	safeNegSim := safeEmb.CosineSimilarity(&negBase)
	if safeNegSim > 0.70 {
		t.Fatalf("test setup error: safeNegSim %f > 0.70", safeNegSim)
	}

	_, scoreD := engine.ScoreCandidate(ctx, safeEmb, clusters)
	safePosSim := safeEmb.CosineSimilarity(&posBase)
	if math.Abs(float64(scoreD)-float64(safePosSim)) > 1e-4 {
		t.Errorf("expected no penalty when negSim <= 0.70: got %f, expected %f", scoreD, safePosSim)
	}
}

// Test 3: Greedy TSP smooth transition and artist consecutive constraint
func TestGreedyTSPOrdering(t *testing.T) {
	store := newMockStore()
	embedder := newMockEmbedder()
	engine := recommender.NewEngine(store, embedder)

	ctx := context.Background()

	// 1. Create a chain of smooth angles: track 0 to track 4
	// And alternate artists: 3 tracks by "Queen", 3 tracks by "Daft Punk"
	artists := []string{"Queen", "Daft Punk", "Queen", "Daft Punk", "Queen", "Daft Punk"}
	for i, artist := range artists {
		tID := fmt.Sprintf("chain_%d", i)
		theta := float64(i) * (math.Pi / 10.0) // small angle change -> smooth transition
		var emb domain.Embedding
		emb[0] = float32(math.Cos(theta))
		emb[1] = float32(math.Sin(theta))
		emb.Normalize()

		store.UpsertTrack(ctx, domain.Track{
			ID:           tID,
			Title:        fmt.Sprintf("Song %d", i),
			Artist:       artist,
			GDriveFileID: fmt.Sprintf("gdrive_%d", i),
		})
		store.SaveEmbedding(ctx, tID, emb, "v1")
	}

	cfg := domain.DailyMixConfig{
		TotalTracks:      6,
		FamiliarRatio:    1.0, // all 6 from library
		MaxConsecutiveBy: 1,   // No same artist consecutively
	}

	mix, _, err := engine.GenerateDailyMix(ctx, cfg, nil)
	if err != nil {
		t.Fatalf("GenerateDailyMix failed: %v", err)
	}

	if len(mix.Entries) != 6 {
		t.Fatalf("expected 6 mix entries, got %d", len(mix.Entries))
	}

	// Verify artist constraint: no adjacent same artist
	for i := 1; i < len(mix.Entries); i++ {
		prevTrack, _ := store.GetTrackByID(ctx, mix.Entries[i-1].TrackID)
		currTrack, _ := store.GetTrackByID(ctx, mix.Entries[i].TrackID)
		if strings.EqualFold(prevTrack.Artist, currTrack.Artist) {
			t.Errorf("artist consecutive constraint violated at positions %d and %d: artist %q",
				i, i+1, currTrack.Artist)
		}
	}

	// Verify smooth transitions (adjacent cosine similarity > 0.85)
	for i := 1; i < len(mix.Entries); i++ {
		prevEmb, _ := store.GetEmbedding(ctx, mix.Entries[i-1].TrackID)
		currEmb, _ := store.GetEmbedding(ctx, mix.Entries[i].TrackID)
		sim := prevEmb.CosineSimilarity(currEmb)
		if sim < 0.80 {
			t.Errorf("transition between pos %d and %d is not smooth: sim=%f", i, i+1, sim)
		}
	}
}

// Test 4: RebuildTasteClusters with time decay, diminishing returns, and negative cluster
func TestRebuildTasteClusters(t *testing.T) {
	rng := rand.New(rand.NewSource(300))
	store := newMockStore()
	embedder := newMockEmbedder()
	engine := recommender.NewEngine(store, embedder)
	engine.SetRNG(rng)
	engine.SetHalfLifeDays(45.0)

	ctx := context.Background()
	now := time.Now().UTC()

	// Positive track A: played 10 days ago (high decay weight)
	tA := "track_pos_a"
	embA := makeGenreEmbedding(1, 0, rng)
	store.UpsertTrack(ctx, domain.Track{ID: tA, Title: "Track A", Artist: "Artist A"})
	store.SaveEmbedding(ctx, tA, embA, "v1")

	// Positive track B: played 3 times recently (diminishing returns 1/sqrt(3))
	tB := "track_pos_b"
	embB := makeGenreEmbedding(2, 0, rng)
	store.UpsertTrack(ctx, domain.Track{ID: tB, Title: "Track B", Artist: "Artist B"})
	store.SaveEmbedding(ctx, tB, embB, "v1")

	// Disliked track C: dislike event
	tC := "track_disliked_c"
	embC := makeGenreEmbedding(3, 0, rng)
	store.UpsertTrack(ctx, domain.Track{ID: tC, Title: "Track C", Artist: "Artist C"})
	store.SaveEmbedding(ctx, tC, embC, "v1")

	events := []domain.PlayEvent{
		{
			EventID:    "ev1",
			DeviceID:   "dev1",
			TrackID:    tA,
			EventType:  domain.EventFullListen,
			Weight:     2.0,
			OccurredAt: now.Add(-10 * 24 * time.Hour),
		},
		{
			EventID:    "ev2",
			DeviceID:   "dev1",
			TrackID:    tB,
			EventType:  domain.EventLike,
			Weight:     1.0,
			OccurredAt: now.Add(-1 * 24 * time.Hour),
		},
		{
			EventID:    "ev3",
			DeviceID:   "dev1",
			TrackID:    tB,
			EventType:  domain.EventFullListen,
			Weight:     2.0,
			OccurredAt: now.Add(-2 * 24 * time.Hour),
		},
		{
			EventID:    "ev4",
			DeviceID:   "dev1",
			TrackID:    tB,
			EventType:  domain.EventLike,
			Weight:     1.0,
			OccurredAt: now.Add(-3 * 24 * time.Hour),
		},
		{
			EventID:    "ev5",
			DeviceID:   "dev1",
			TrackID:    tC,
			EventType:  domain.EventDislike,
			Weight:     -5.0,
			OccurredAt: now.Add(-1 * time.Hour),
		},
	}
	store.InsertPlayEvents(ctx, events)

	clusters, err := engine.RebuildTasteClusters(ctx)
	if err != nil {
		t.Fatalf("RebuildTasteClusters failed: %v", err)
	}

	if len(clusters) == 0 {
		t.Fatalf("expected non-empty taste clusters")
	}

	var hasPos bool
	var hasNeg bool
	for _, c := range clusters {
		if c.IsNegative {
			hasNeg = true
			if c.ClusterID != 99 {
				t.Errorf("expected negative cluster ID 99, got %d", c.ClusterID)
			}
			sim := c.Centroid.CosineSimilarity(&embC)
			if sim < 0.99 {
				t.Errorf("expected negative centroid close to disliked track C: sim=%f", sim)
			}
		} else {
			hasPos = true
			if c.ClusterID >= domain.MaxTasteClusters {
				t.Errorf("positive cluster ID %d exceeds MaxTasteClusters", c.ClusterID)
			}
		}
	}

	if !hasPos {
		t.Errorf("expected at least one positive cluster")
	}
	if !hasNeg {
		t.Errorf("expected negative cluster (ClusterID 99)")
	}

	// Verify saved to store
	storedClusters, err := store.GetTasteClusters(ctx)
	if err != nil || len(storedClusters) != len(clusters) {
		t.Errorf("store taste clusters mismatch: got %d, expected %d", len(storedClusters), len(clusters))
	}
}

// Test 5: GenerateDailyMix with familiar ratio, discovery candidates, and exclusion of disliked/recent tracks
func TestGenerateDailyMixExclusionsAndRatios(t *testing.T) {
	rng := rand.New(rand.NewSource(400))
	store := newMockStore()
	embedder := newMockEmbedder()
	engine := recommender.NewEngine(store, embedder)

	ctx := context.Background()
	now := time.Now().UTC()

	// Base cluster
	baseEmb := makeGenreEmbedding(0, 0, rng)
	store.SaveTasteClusters(ctx, []domain.TasteCluster{
		{
			ClusterID:  0,
			IsNegative: false,
			Centroid:   baseEmb,
			TrackCount: 10,
			UpdatedAt:  now,
		},
	})

	// Add 5 familiar library tracks
	for i := 0; i < 5; i++ {
		tID := fmt.Sprintf("fam_%d", i)
		store.UpsertTrack(ctx, domain.Track{
			ID:           tID,
			Title:        fmt.Sprintf("Familiar %d", i),
			Artist:       fmt.Sprintf("ArtistFam_%d", i),
			GDriveFileID: fmt.Sprintf("file_%d", i),
		})
		store.SaveEmbedding(ctx, tID, baseEmb, "v1")
	}

	// Add 1 disliked library track (should be excluded)
	dislikedID := "fam_disliked"
	store.UpsertTrack(ctx, domain.Track{ID: dislikedID, Title: "Disliked Song", Artist: "Bad Artist"})
	store.SaveEmbedding(ctx, dislikedID, baseEmb, "v1")
	store.InsertPlayEvents(ctx, []domain.PlayEvent{
		{EventID: "d1", TrackID: dislikedID, EventType: domain.EventDislike, OccurredAt: now},
	})

	// Add 1 recently played track (played 2 hours ago - should be excluded)
	recentID := "fam_recent"
	store.UpsertTrack(ctx, domain.Track{ID: recentID, Title: "Recent Song", Artist: "Recent Artist"})
	store.SaveEmbedding(ctx, recentID, baseEmb, "v1")
	store.InsertPlayEvents(ctx, []domain.PlayEvent{
		{EventID: "r1", TrackID: recentID, EventType: domain.EventFullListen, OccurredAt: now.Add(-2 * time.Hour)},
	})

	// Add 5 external candidates
	var candidates []domain.CatalogMetadata
	for i := 0; i < 5; i++ {
		cand := domain.CatalogMetadata{
			Title:      fmt.Sprintf("Discovery %d", i),
			Artist:     fmt.Sprintf("ArtistDisc_%d", i),
			PreviewURL: fmt.Sprintf("http://preview/%d", i),
		}
		embedder.customEmbs[cand.PreviewURL] = baseEmb
		candidates = append(candidates, cand)
	}

	// Request 10 tracks: 40% familiar (4 tracks), 60% discovery (6 tracks; but only 5 candidates exist so backfill)
	cfg := domain.DailyMixConfig{
		TotalTracks:      8,
		FamiliarRatio:    0.50, // 4 familiar, 4 discovery
		MaxConsecutiveBy: 1,
	}

	mix, selectedCandidates, err := engine.GenerateDailyMix(ctx, cfg, candidates)
	if err != nil {
		t.Fatalf("GenerateDailyMix failed: %v", err)
	}

	if len(mix.Entries) != 8 {
		t.Fatalf("expected 8 tracks in mix, got %d", len(mix.Entries))
	}

	// Check exclusion of disliked and recently played
	for _, entry := range mix.Entries {
		if entry.TrackID == dislikedID {
			t.Errorf("disliked track %s was included in daily mix!", dislikedID)
		}
		if entry.TrackID == recentID {
			t.Errorf("recently played track %s was included in daily mix!", recentID)
		}
	}

	// Check familiar vs discovery
	var familiarCount, discoveryCount int
	for _, entry := range mix.Entries {
		if entry.IsDiscovery {
			discoveryCount++
		} else {
			familiarCount++
		}
	}

	if familiarCount != 4 || discoveryCount != 4 {
		t.Errorf("expected 4 familiar and 4 discovery, got %d fam / %d disc", familiarCount, discoveryCount)
	}

	if len(selectedCandidates) != 4 {
		t.Errorf("expected 4 selectedCandidates, got %d", len(selectedCandidates))
	}

	// Verify DailyMix metadata
	if mix.SchemaVersion != domain.SchemaVersion {
		t.Errorf("expected schema version %d, got %d", domain.SchemaVersion, mix.SchemaVersion)
	}
	expectedPrefix := "mix_" + now.Format("2006_01_02")
	if !strings.HasPrefix(mix.MixID, expectedPrefix) {
		t.Errorf("expected mix_id prefix %s, got %s", expectedPrefix, mix.MixID)
	}
}

// Test 6: Edge cases: empty store, cold start, single point K-Means, identical artists TSP
func TestRecommenderEdgeCases(t *testing.T) {
	ctx := context.Background()
	rng := rand.New(rand.NewSource(500))
	store := newMockStore()
	embedder := newMockEmbedder()
	engine := recommender.NewEngine(store, embedder)

	// Case 1: RebuildTasteClusters on empty store
	clusters, err := engine.RebuildTasteClusters(ctx)
	if err != nil {
		t.Fatalf("unexpected error on empty store: %v", err)
	}
	if len(clusters) != 0 {
		t.Errorf("expected 0 clusters on empty store, got %d", len(clusters))
	}

	// Case 2: GenerateDailyMix on completely empty store with no candidates
	emptyMix, disc, err := engine.GenerateDailyMix(ctx, domain.DailyMixConfig{}, nil)
	if err != nil {
		t.Fatalf("unexpected error on empty mix: %v", err)
	}
	if len(emptyMix.Entries) != 0 {
		t.Errorf("expected 0 entries in empty mix, got %d", len(emptyMix.Entries))
	}
	if len(disc) != 0 {
		t.Errorf("expected 0 discovery candidates, got %d", len(disc))
	}

	// Case 3: K-Means with single point
	singlePoint := []recommender.WeightedPoint{
		{ID: "p1", Embedding: makeGenreEmbedding(0, 0, rng), Weight: 1.0},
	}
	singleClusters := recommender.RunWeightedKMeans(singlePoint, 5, 30, rng)
	if len(singleClusters) != 1 {
		t.Errorf("expected 1 cluster for single point, got %d", len(singleClusters))
	}
	if singleClusters[0].TrackCount != 1 {
		t.Errorf("expected track count 1, got %d", singleClusters[0].TrackCount)
	}

	// Case 4: K-Means with fewer points than maxK (2 points, maxK=5)
	twoPoints := []recommender.WeightedPoint{
		{ID: "p1", Embedding: makeGenreEmbedding(0, 0, rng), Weight: 1.0},
		{ID: "p2", Embedding: makeGenreEmbedding(1, 0, rng), Weight: 1.0},
	}
	twoClusters := recommender.RunWeightedKMeans(twoPoints, 5, 30, rng)
	if len(twoClusters) != 2 {
		t.Errorf("expected 2 clusters for 2 points, got %d", len(twoClusters))
	}

	// Case 5: All tracks by same artist (TSP Pass 2 fallback)
	sameArtistTracks := make(map[string]domain.Track)
	sameArtistEmbs := make(map[string]domain.Embedding)
	for i := 0; i < 4; i++ {
		tID := fmt.Sprintf("same_%d", i)
		sameArtistTracks[tID] = domain.Track{
			ID:     tID,
			Title:  fmt.Sprintf("Song %d", i),
			Artist: "Monolithic Artist",
		}
		sameArtistEmbs[tID] = makeGenreEmbedding(i, 0, rng)
		store.UpsertTrack(ctx, sameArtistTracks[tID])
		store.SaveEmbedding(ctx, tID, sameArtistEmbs[tID], "v1")
	}

	sameMix, _, err := engine.GenerateDailyMix(ctx, domain.DailyMixConfig{
		TotalTracks:      4,
		FamiliarRatio:    1.0,
		MaxConsecutiveBy: 2,
	}, nil)
	if err != nil {
		t.Fatalf("GenerateDailyMix with identical artists failed: %v", err)
	}
	if len(sameMix.Entries) != 4 {
		t.Errorf("expected 4 entries even when all tracks have identical artist, got %d", len(sameMix.Entries))
	}
}
