package recommender

import (
	"math"
	"math/rand"
	"time"

	"razhintify/internal/domain"
)

// WeightedPoint represents a sample track with embedding and decayed weight.
type WeightedPoint struct {
	ID        string
	Embedding domain.Embedding
	Weight    float64
}

// RunWeightedKMeans clusters points into up to maxK positive domain.TasteCluster centroids
// using weighted K-Means with K-Means++ initialization.
// Each centroid is guaranteed to be L2-normalized.
func RunWeightedKMeans(points []WeightedPoint, maxK int, maxIter int, rng *rand.Rand) []domain.TasteCluster {
	n := len(points)
	if n == 0 {
		return nil
	}
	if maxK <= 0 {
		maxK = domain.MaxTasteClusters
	}
	if maxIter <= 0 {
		maxIter = 30
	}
	if rng == nil {
		rng = rand.New(rand.NewSource(time.Now().UnixNano()))
	}

	k := maxK
	if n < k {
		k = n
	}

	// 1. K-Means++ initialization
	centroids := initKMeansPlusPlus(points, k, rng)

	// 2. Iterative optimization (max maxIter iterations)
	clusterAssign := make([]int, n)
	for iter := 0; iter < maxIter; iter++ {
		changed := false

		// Assignment step: assign each point to the closest centroid (maximum cosine similarity)
		for i := 0; i < n; i++ {
			bestJ := 0
			bestSim := float32(-math.MaxFloat32)
			for j := 0; j < k; j++ {
				sim := points[i].Embedding.CosineSimilarity(&centroids[j])
				if sim > bestSim {
					bestSim = sim
					bestJ = j
				}
			}
			if clusterAssign[i] != bestJ {
				clusterAssign[i] = bestJ
				changed = true
			}
		}

		if !changed && iter > 0 {
			break
		}

		// Update step: recompute weighted centroids
		sums := make([][domain.EmbeddingDim]float64, k)
		weights := make([]float64, k)
		counts := make([]int, k)

		for i := 0; i < n; i++ {
			cID := clusterAssign[i]
			w := points[i].Weight
			if w <= 0 {
				w = 1.0
			}
			weights[cID] += w
			counts[cID]++
			for d := 0; d < domain.EmbeddingDim; d++ {
				sums[cID][d] += float64(points[i].Embedding[d]) * w
			}
		}

		for j := 0; j < k; j++ {
			if counts[j] == 0 {
				// Empty cluster handling: reseed with the point that is farthest from its assigned centroid
				farthestIdx := 0
				minSim := float32(math.MaxFloat32)
				for i := 0; i < n; i++ {
					cID := clusterAssign[i]
					sim := points[i].Embedding.CosineSimilarity(&centroids[cID])
					if sim < minSim {
						minSim = sim
						farthestIdx = i
					}
				}
				centroids[j] = points[farthestIdx].Embedding
				centroids[j].Normalize()
				continue
			}

			w := weights[j]
			var newC domain.Embedding
			for d := 0; d < domain.EmbeddingDim; d++ {
				newC[d] = float32(sums[j][d] / w)
			}
			newC.Normalize()
			centroids[j] = newC
		}
	}

	// Final counts
	counts := make([]int, k)
	for i := 0; i < n; i++ {
		counts[clusterAssign[i]]++
	}

	now := time.Now().UTC()
	clusters := make([]domain.TasteCluster, k)
	for j := 0; j < k; j++ {
		clusters[j] = domain.TasteCluster{
			ClusterID:  j,
			IsNegative: false,
			Centroid:   centroids[j],
			TrackCount: counts[j],
			UpdatedAt:  now,
		}
	}

	return clusters
}

// initKMeansPlusPlus selects k initial centroids using the K-Means++ probabilistic scheme.
func initKMeansPlusPlus(points []WeightedPoint, k int, rng *rand.Rand) []domain.Embedding {
	n := len(points)
	centroids := make([]domain.Embedding, k)

	// Step 1: Pick first centroid with probability proportional to point weight
	var totalWeight float64
	for i := 0; i < n; i++ {
		w := points[i].Weight
		if w <= 0 {
			w = 1.0
		}
		totalWeight += w
	}

	r := rng.Float64() * totalWeight
	var cumWeight float64
	firstIdx := 0
	for i := 0; i < n; i++ {
		w := points[i].Weight
		if w <= 0 {
			w = 1.0
		}
		cumWeight += w
		if cumWeight >= r {
			firstIdx = i
			break
		}
	}
	centroids[0] = points[firstIdx].Embedding
	centroids[0].Normalize()

	// Step 2: Pick subsequent centroids
	for j := 1; j < k; j++ {
		distSq := make([]float64, n)
		var totalDistSq float64

		for i := 0; i < n; i++ {
			// Find closest existing centroid (highest cosine similarity)
			maxSim := float32(-1.0)
			for c := 0; c < j; c++ {
				sim := points[i].Embedding.CosineSimilarity(&centroids[c])
				if sim > maxSim {
					maxSim = sim
				}
			}
			// Cosine distance = 1.0 - sim
			cosDist := float64(1.0 - maxSim)
			if cosDist < 0 {
				cosDist = 0
			}
			w := points[i].Weight
			if w <= 0 {
				w = 1.0
			}
			d2 := w * cosDist * cosDist
			distSq[i] = d2
			totalDistSq += d2
		}

		if totalDistSq <= 1e-12 {
			centroids[j] = points[rng.Intn(n)].Embedding
			centroids[j].Normalize()
			continue
		}

		r = rng.Float64() * totalDistSq
		var cumDist float64
		chosenIdx := 0
		for i := 0; i < n; i++ {
			cumDist += distSq[i]
			if cumDist >= r {
				chosenIdx = i
				break
			}
		}
		centroids[j] = points[chosenIdx].Embedding
		centroids[j].Normalize()
	}

	return centroids
}

// ComputeNegativeCluster calculates the normalized mean centroid of disliked tracks as ClusterID 99.
func ComputeNegativeCluster(dislikedEmbeddings []domain.Embedding, now time.Time) *domain.TasteCluster {
	if len(dislikedEmbeddings) == 0 {
		return nil
	}
	var sum [domain.EmbeddingDim]float64
	for _, emb := range dislikedEmbeddings {
		for d := 0; d < domain.EmbeddingDim; d++ {
			sum[d] += float64(emb[d])
		}
	}
	var centroid domain.Embedding
	for d := 0; d < domain.EmbeddingDim; d++ {
		centroid[d] = float32(sum[d] / float64(len(dislikedEmbeddings)))
	}
	centroid.Normalize()

	return &domain.TasteCluster{
		ClusterID:  99,
		IsNegative: true,
		Centroid:   centroid,
		TrackCount: len(dislikedEmbeddings),
		UpdatedAt:  now,
	}
}
