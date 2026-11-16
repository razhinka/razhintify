package recommender

import (
	"context"
	"fmt"
	"math"
	"math/rand"
	"sort"
	"strings"
	"sync"
	"time"

	"razhintify/internal/domain"
)

var _ domain.RecommendationEngine = (*Engine)(nil)

// Engine implements domain.RecommendationEngine using weighted K-Means clustering
// and greedy TSP traversal for daily mix generation.
type Engine struct {
	store        domain.StorageRepository
	embedder     domain.VectorEmbedder
	halfLifeDays float64
	rng          *rand.Rand
	mu           sync.Mutex
}

// NewEngine creates a new recommendation engine.
func NewEngine(store domain.StorageRepository, embedder domain.VectorEmbedder) *Engine {
	return &Engine{
		store:        store,
		embedder:     embedder,
		halfLifeDays: 45.0,
	}
}

// SetRNG sets a custom random number generator (e.g. for deterministic unit testing).
func (e *Engine) SetRNG(rng *rand.Rand) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.rng = rng
}

// SetHalfLifeDays sets the exponential time decay half-life in days (default 45.0).
func (e *Engine) SetHalfLifeDays(days float64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.halfLifeDays = days
}

// RebuildTasteClusters rebuilds up to 5 positive taste centroids and 1 negative cluster
// based on user play history, time decay, and diminishing returns.
func (e *Engine) RebuildTasteClusters(ctx context.Context) ([]domain.TasteCluster, error) {
	events, err := e.store.ListPlayEventsSince(ctx, 0)
	if err != nil {
		return nil, fmt.Errorf("recommender: failed to list play events: %w", err)
	}

	allEmbeddings, err := e.store.GetAllEmbeddings(ctx)
	if err != nil {
		return nil, fmt.Errorf("recommender: failed to fetch embeddings: %w", err)
	}

	dislikedIDs, err := e.store.GetDislikedTrackIDs(ctx)
	if err != nil {
		dislikedIDs = make(map[string]struct{})
	}

	e.mu.Lock()
	halfLife := e.halfLifeDays
	if halfLife <= 0 {
		halfLife = 45.0
	}
	rng := e.rng
	if rng == nil {
		rng = rand.New(rand.NewSource(time.Now().UnixNano()))
	}
	e.mu.Unlock()

	now := time.Now().UTC()

	type trackAccum struct {
		playCount          int
		totalDecayedWeight float64
		hasDislike         bool
	}
	accumMap := make(map[string]*trackAccum)

	for _, ev := range events {
		acc, ok := accumMap[ev.TrackID]
		if !ok {
			acc = &trackAccum{}
			accumMap[ev.TrackID] = acc
		}

		if ev.EventType == domain.EventDislike {
			acc.hasDislike = true
			dislikedIDs[ev.TrackID] = struct{}{}
			continue
		}

		acc.playCount++
		w := ev.Weight
		if w == 0 {
			w = ev.EventType.DefaultWeight()
		}

		if w > 0 {
			daysSince := now.Sub(ev.OccurredAt).Hours() / 24.0
			if daysSince < 0 {
				daysSince = 0
			}
			decayed := w * math.Pow(0.5, daysSince/halfLife)
			acc.totalDecayedWeight += decayed
		} else {
			// e.g. early_skip (-1.0)
			acc.totalDecayedWeight += w
		}
	}

	// Register any tracks from dislikedIDs
	for tid := range dislikedIDs {
		if acc, ok := accumMap[tid]; ok {
			acc.hasDislike = true
		} else {
			accumMap[tid] = &trackAccum{hasDislike: true}
		}
	}

	var positivePoints []WeightedPoint
	var dislikedEmbeddings []domain.Embedding

	for tid, acc := range accumMap {
		emb, hasEmb := allEmbeddings[tid]
		if acc.hasDislike {
			if hasEmb {
				dislikedEmbeddings = append(dislikedEmbeddings, emb)
			}
			continue
		}

		if acc.totalDecayedWeight > 0 && hasEmb {
			pc := acc.playCount
			if pc < 1 {
				pc = 1
			}
			finalWeight := acc.totalDecayedWeight * (1.0 / math.Sqrt(float64(pc)))
			positivePoints = append(positivePoints, WeightedPoint{
				ID:        tid,
				Embedding: emb,
				Weight:    finalWeight,
			})
		}
	}

	var allClusters []domain.TasteCluster

	if len(positivePoints) > 0 {
		posClusters := RunWeightedKMeans(positivePoints, domain.MaxTasteClusters, 30, rng)
		allClusters = append(allClusters, posClusters...)
	}

	if len(dislikedEmbeddings) > 0 {
		negCluster := ComputeNegativeCluster(dislikedEmbeddings, now)
		if negCluster != nil {
			allClusters = append(allClusters, *negCluster)
		}
	}

	if err := e.store.SaveTasteClusters(ctx, allClusters); err != nil {
		return nil, fmt.Errorf("recommender: failed to save taste clusters: %w", err)
	}

	return allClusters, nil
}

// ScoreCandidate evaluates a track embedding against active taste clusters.
// Finds maxPos = max(emb.CosineSimilarity(&c.Centroid)) across positive clusters (!c.IsNegative).
// For negative cluster (c.IsNegative), if negSim := emb.CosineSimilarity(&c.Centroid); negSim > 0.70,
// subtracts penalty 0.5 * negSim.
// Returns bestClusterID and final score.
func (e *Engine) ScoreCandidate(ctx context.Context, emb domain.Embedding, clusters []domain.TasteCluster) (int, float32) {
	bestClusterID := -1
	var maxPos float32 = -1.0

	normEmb := emb
	normEmb.Normalize()

	for _, c := range clusters {
		if !c.IsNegative {
			sim := normEmb.CosineSimilarity(&c.Centroid)
			if sim > maxPos {
				maxPos = sim
				bestClusterID = c.ClusterID
			}
		}
	}

	if bestClusterID == -1 {
		maxPos = 0.0
		if len(clusters) > 0 {
			bestClusterID = clusters[0].ClusterID
		}
	}

	var penalty float32 = 0.0
	for _, c := range clusters {
		if c.IsNegative {
			negSim := normEmb.CosineSimilarity(&c.Centroid)
			if negSim > 0.70 {
				penalty += 0.5 * negSim
			}
		}
	}

	score := maxPos - penalty
	return bestClusterID, score
}

type playlistCandidateItem struct {
	trackID      string
	artist       string
	title        string
	gdriveFileID string
	embedding    domain.Embedding
	score        float32
	clusterID    int
	isDiscovery  bool
	meta         domain.CatalogMetadata
}

// GenerateDailyMix creates a balanced daily mix playlist according to DailyMixConfig
// and returns both the playlist and the list of selected discovery candidates.
func (e *Engine) GenerateDailyMix(
	ctx context.Context,
	cfg domain.DailyMixConfig,
	candidates []domain.CatalogMetadata,
) (*domain.DailyMix, []domain.CatalogMetadata, error) {
	if cfg.TotalTracks <= 0 {
		cfg.TotalTracks = 50
	}
	if cfg.FamiliarRatio <= 0 {
		cfg.FamiliarRatio = 0.40
	}
	if cfg.HalfLifeDays <= 0 {
		cfg.HalfLifeDays = 45.0
	}
	if cfg.MaxConsecutiveBy <= 0 {
		cfg.MaxConsecutiveBy = 1
	}

	// 1. Taste clusters
	clusters, err := e.store.GetTasteClusters(ctx)
	if err != nil || len(clusters) == 0 {
		clusters, err = e.RebuildTasteClusters(ctx)
		if err != nil {
			clusters = nil
		}
	}

	// 2. Disliked tracks
	dislikedIDs, err := e.store.GetDislikedTrackIDs(ctx)
	if err != nil {
		dislikedIDs = make(map[string]struct{})
	}

	// 3. Recently played tracks (last 24 hours)
	cutoff := time.Now().Add(-24 * time.Hour).Unix()
	recentEvents, err := e.store.ListPlayEventsSince(ctx, cutoff)
	recentMap := make(map[string]struct{})
	if err == nil {
		for _, ev := range recentEvents {
			recentMap[ev.TrackID] = struct{}{}
		}
	}

	// 4. Library tracks and embeddings
	allTracks, err := e.store.ListAllTracks(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("recommender: failed to list tracks: %w", err)
	}

	embeddings, err := e.store.GetAllEmbeddings(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("recommender: failed to get all embeddings: %w", err)
	}

	// 5. Eligible familiar tracks
	var eligibleFamiliar []playlistCandidateItem
	for _, tr := range allTracks {
		if _, isDisliked := dislikedIDs[tr.ID]; isDisliked {
			continue
		}
		if _, isRecent := recentMap[tr.ID]; isRecent {
			continue
		}
		emb, hasEmb := embeddings[tr.ID]
		if !hasEmb {
			continue
		}
		clusterID, score := e.ScoreCandidate(ctx, emb, clusters)
		eligibleFamiliar = append(eligibleFamiliar, playlistCandidateItem{
			trackID:      tr.ID,
			artist:       tr.Artist,
			title:        tr.Title,
			gdriveFileID: tr.GDriveFileID,
			embedding:    emb,
			score:        score,
			clusterID:    clusterID,
			isDiscovery:  false,
		})
	}

	sort.Slice(eligibleFamiliar, func(i, j int) bool {
		return eligibleFamiliar[i].score > eligibleFamiliar[j].score
	})

	// 6. Eligible discovery candidates
	var eligibleDiscovery []playlistCandidateItem
	seenCandidateIDs := make(map[string]struct{})
	for _, tr := range eligibleFamiliar {
		seenCandidateIDs[tr.trackID] = struct{}{}
	}

	for _, c := range candidates {
		candID := domain.GenerateTrackID(c.Artist, c.Title)
		if _, seen := seenCandidateIDs[candID]; seen {
			continue
		}
		if _, isDisliked := dislikedIDs[candID]; isDisliked {
			continue
		}
		if _, isRecent := recentMap[candID]; isRecent {
			continue
		}
		seenCandidateIDs[candID] = struct{}{}

		var emb domain.Embedding
		var gotEmb bool

		if e.embedder != nil && c.PreviewURL != "" {
			eEmb, err := e.embedder.EmbedPreviewURL(ctx, c.PreviewURL)
			if err == nil {
				emb = eEmb
				gotEmb = true
			}
		}
		if !gotEmb {
			if sEmb, ok := embeddings[candID]; ok {
				emb = sEmb
				gotEmb = true
			}
		}

		if !gotEmb {
			continue
		}

		clusterID, score := e.ScoreCandidate(ctx, emb, clusters)
		eligibleDiscovery = append(eligibleDiscovery, playlistCandidateItem{
			trackID:      candID,
			artist:       c.Artist,
			title:        c.Title,
			gdriveFileID: "",
			embedding:    emb,
			score:        score,
			clusterID:    clusterID,
			isDiscovery:  true,
			meta:         c,
		})
	}

	sort.Slice(eligibleDiscovery, func(i, j int) bool {
		return eligibleDiscovery[i].score > eligibleDiscovery[j].score
	})

	// 7. Select counts based on cfg.FamiliarRatio and cfg.TotalTracks
	targetFamiliarCount := int(float64(cfg.TotalTracks) * cfg.FamiliarRatio)
	numFamiliar := len(eligibleFamiliar)
	if numFamiliar > targetFamiliarCount {
		numFamiliar = targetFamiliarCount
	}
	selectedFamiliar := eligibleFamiliar[:numFamiliar]

	neededDiscovery := cfg.TotalTracks - len(selectedFamiliar)
	numDiscovery := len(eligibleDiscovery)
	if numDiscovery > neededDiscovery {
		numDiscovery = neededDiscovery
	}
	selectedDiscovery := eligibleDiscovery[:numDiscovery]

	// If discovery didn't fill all slots, backfill from remaining familiar
	if len(selectedFamiliar)+len(selectedDiscovery) < cfg.TotalTracks && len(eligibleFamiliar) > numFamiliar {
		extraNeeded := cfg.TotalTracks - (len(selectedFamiliar) + len(selectedDiscovery))
		availExtra := len(eligibleFamiliar) - numFamiliar
		toTake := availExtra
		if toTake > extraNeeded {
			toTake = extraNeeded
		}
		selectedFamiliar = append(selectedFamiliar, eligibleFamiliar[numFamiliar:numFamiliar+toTake]...)
	}

	// 8. Combine into candidate pool
	pool := make([]playlistCandidateItem, 0, len(selectedFamiliar)+len(selectedDiscovery))
	pool = append(pool, selectedFamiliar...)
	pool = append(pool, selectedDiscovery...)

	// 9. Order pool via greedy TSP
	ordered := greedyTSPOrder(pool, cfg.MaxConsecutiveBy)

	// 10. Construct DailyMix response
	now := time.Now().UTC()
	entries := make([]domain.DailyMixEntry, len(ordered))
	var selectedCandidates []domain.CatalogMetadata

	for i, item := range ordered {
		reason := fmt.Sprintf("cluster_%d_favorite", item.clusterID)
		if item.isDiscovery {
			reason = fmt.Sprintf("cluster_%d_discovery", item.clusterID)
			selectedCandidates = append(selectedCandidates, item.meta)
		} else if item.clusterID < 0 {
			reason = "library_favorite"
		}

		entries[i] = domain.DailyMixEntry{
			Position:         i + 1,
			TrackID:          item.trackID,
			GDriveFileID:     item.gdriveFileID,
			MatchedClusterID: item.clusterID,
			SimilarityScore:  item.score,
			IsDiscovery:      item.isDiscovery,
			Reason:           reason,
		}
	}

	mix := &domain.DailyMix{
		SchemaVersion: domain.SchemaVersion,
		MixID:         fmt.Sprintf("mix_%s", now.Format("2006_01_02")),
		GeneratedAt:   now,
		FamiliarRatio: cfg.FamiliarRatio,
		Entries:       entries,
	}

	return mix, selectedCandidates, nil
}

// greedyTSPOrder orders items to maximize cosine similarity between consecutive tracks
// while constraining artists so that no identical artist appears within maxConsecutiveBy positions.
func greedyTSPOrder(pool []playlistCandidateItem, maxConsecutiveBy int) []playlistCandidateItem {
	n := len(pool)
	if n <= 1 {
		return pool
	}
	if maxConsecutiveBy <= 0 {
		maxConsecutiveBy = 1
	}

	placed := make([]bool, n)
	ordered := make([]playlistCandidateItem, 0, n)

	// Start with highest scoring track
	startIdx := 0
	bestScore := float32(-math.MaxFloat32)
	for i, item := range pool {
		if item.score > bestScore {
			bestScore = item.score
			startIdx = i
		}
	}

	placed[startIdx] = true
	ordered = append(ordered, pool[startIdx])

	for step := 1; step < n; step++ {
		prevEmb := ordered[len(ordered)-1].embedding

		bestIdx := -1
		bestSim := float32(-math.MaxFloat32)

		// Pass 1: find unplaced item satisfying the artist constraint
		for i := 0; i < n; i++ {
			if placed[i] {
				continue
			}

			artistViolated := false
			checkDepth := len(ordered)
			if checkDepth > maxConsecutiveBy {
				checkDepth = maxConsecutiveBy
			}
			for k := 1; k <= checkDepth; k++ {
				recentArtist := ordered[len(ordered)-k].artist
				if strings.EqualFold(strings.TrimSpace(recentArtist), strings.TrimSpace(pool[i].artist)) {
					artistViolated = true
					break
				}
			}

			if artistViolated {
				continue
			}

			sim := prevEmb.CosineSimilarity(&pool[i].embedding)
			if sim > bestSim {
				bestSim = sim
				bestIdx = i
			}
		}

		// Pass 2: fallback if every remaining track violates the artist constraint
		if bestIdx == -1 {
			for i := 0; i < n; i++ {
				if placed[i] {
					continue
				}
				sim := prevEmb.CosineSimilarity(&pool[i].embedding)
				if sim > bestSim {
					bestSim = sim
					bestIdx = i
				}
			}
		}

		if bestIdx != -1 {
			placed[bestIdx] = true
			ordered = append(ordered, pool[bestIdx])
		}
	}

	return ordered
}
