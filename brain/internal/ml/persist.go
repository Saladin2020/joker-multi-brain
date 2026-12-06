package ml

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"
)

type Snapshot struct {
	// Legacy single-family fields (mr_arb)
	Weights   map[string]float64 `json:"weights,omitempty"`
	Bias      float64            `json:"bias,omitempty"`
	TrainedAt string             `json:"trained_at,omitempty"`
	Samples   int                `json:"samples,omitempty"`
	// Multi-family
	Families map[string]familySnap `json:"families,omitempty"`
	SavedAt  string                `json:"saved_at"`
}

type familySnap struct {
	Weights   map[string]float64 `json:"weights"`
	Bias      float64            `json:"bias"`
	TrainedAt string             `json:"trained_at"`
	Samples   int                `json:"samples"`
}

func (m *StubModel) Save(path string) error {
	m.mu.RLock()
	defer m.mu.RUnlock()
	snap := Snapshot{
		Families: map[string]familySnap{},
		SavedAt:  time.Now().Format(time.RFC3339),
	}
	for name, fs := range m.families {
		w := map[string]float64{}
		for k, v := range fs.weights {
			w[k] = v
		}
		snap.Families[name] = familySnap{
			Weights: w, Bias: fs.bias, TrainedAt: fs.trainedAt, Samples: fs.samples,
		}
		if name == FamilyMRArb {
			snap.Weights = w
			snap.Bias = fs.bias
			snap.TrainedAt = fs.trainedAt
			snap.Samples = fs.samples
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}

func (m *StubModel) Load(path string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var snap Snapshot
	if err := json.Unmarshal(b, &snap); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.families == nil {
		fresh := NewStub()
		m.families = fresh.families
	}
	if len(snap.Families) > 0 {
		for name, fs := range snap.Families {
			cur := m.families[name]
			if cur == nil {
				cur = newFamily(name, map[string]float64{}, 0)
				m.families[name] = cur
			}
			if fs.Weights != nil {
				for k, v := range fs.Weights {
					cur.weights[k] = v
				}
			}
			cur.bias = fs.Bias
			cur.trainedAt = fs.TrainedAt
			cur.samples = fs.Samples
		}
		return nil
	}
	// legacy single model → mr_arb
	cur := m.families[FamilyMRArb]
	if cur == nil {
		cur = newFamily(FamilyMRArb, map[string]float64{}, 0)
		m.families[FamilyMRArb] = cur
	}
	if snap.Weights != nil {
		for k, v := range snap.Weights {
			cur.weights[k] = v
		}
	}
	cur.bias = snap.Bias
	cur.trainedAt = snap.TrainedAt
	cur.samples = snap.Samples
	return nil
}

type TrainSample struct {
	Features Features
	Label    float64
	Family   string
}

func (m *StubModel) BatchTrain(samples []TrainSample, epochs int, lr float64) int {
	if epochs <= 0 {
		epochs = 20
	}
	if lr <= 0 {
		lr = 0.05
	}
	n := 0
	for e := 0; e < epochs; e++ {
		for _, s := range samples {
			fam := s.Family
			if fam == "" {
				fam = FamilyMRArb
			}
			m.OnlineUpdateFor(fam, s.Features, s.Label, lr)
			n++
		}
	}
	stamp := "batch-v2-" + time.Now().Format("20060102-1504")
	seen := map[string]bool{}
	m.mu.Lock()
	for _, s := range samples {
		fam := s.Family
		if fam == "" {
			fam = FamilyMRArb
		}
		if seen[fam] {
			continue
		}
		seen[fam] = true
		if fs := m.families[fam]; fs != nil {
			fs.trainedAt = stamp + "-" + fam
		}
	}
	m.mu.Unlock()
	return n
}

type WalkForwardResult struct {
	OK           bool                         `json:"ok"`
	TrainN       int                          `json:"train_n"`
	TestN        int                          `json:"test_n"`
	TrainUpdates int                          `json:"train_updates"`
	HitRate      float64                      `json:"hit_rate"`
	AvgConf      float64                      `json:"avg_conf"`
	Folds        int                          `json:"folds"`
	Note         string                       `json:"note,omitempty"`
	ByFamily     map[string]WalkForwardResult `json:"by_family,omitempty"`
}

// FamilyProgress reports when one family fold-train finishes.
type FamilyProgress func(family string, fr WalkForwardResult)

func (m *StubModel) WalkForwardTrain(samples []TrainSample, folds int, trainRatio float64, epochs int, lr float64, reverseNewestFirst bool) WalkForwardResult {
	return m.WalkForwardTrainProgress(samples, folds, trainRatio, epochs, lr, reverseNewestFirst, nil)
}

func (m *StubModel) WalkForwardTrainProgress(samples []TrainSample, folds int, trainRatio float64, epochs int, lr float64, reverseNewestFirst bool, onFam FamilyProgress) WalkForwardResult {
	res := WalkForwardResult{Folds: folds, ByFamily: map[string]WalkForwardResult{}}
	if len(samples) < 8 {
		res.Note = "need at least 8 samples"
		return res
	}
	byFam := map[string][]TrainSample{}
	for _, s := range samples {
		fam := s.Family
		if fam == "" {
			fam = FamilyMRArb
		}
		byFam[fam] = append(byFam[fam], s)
	}
	// Prefer explicit families; fall back to single pool if none tagged.
	if len(byFam) == 0 {
		byFam[FamilyMRArb] = samples
	}
	totalConf, totalTest, totalUpdates, totalTrain, hits := 0.0, 0, 0, 0, 0
	notes := []string{}
	type famJob struct {
		fam string
		fr  WalkForwardResult
	}
	jobs := make([]famJob, 0, len(byFam))
	var wg sync.WaitGroup
	var mu sync.Mutex
	for fam, famSamples := range byFam {
		wg.Add(1)
		go func(fam string, famSamples []TrainSample) {
			defer wg.Done()
			fr := m.walkForwardOneFamily(fam, famSamples, folds, trainRatio, epochs, lr, reverseNewestFirst)
			mu.Lock()
			jobs = append(jobs, famJob{fam: fam, fr: fr})
			mu.Unlock()
			if onFam != nil {
				onFam(fam, fr)
			}
		}(fam, famSamples)
	}
	wg.Wait()
	for _, j := range jobs {
		fam, fr := j.fam, j.fr
		res.ByFamily[fam] = fr
		if fr.Note != "" {
			notes = append(notes, fam+": "+fr.Note)
		}
		hits += int(fr.HitRate*float64(fr.TestN) + 0.5)
		totalConf += fr.AvgConf * float64(fr.TestN)
		totalTest += fr.TestN
		totalUpdates += fr.TrainUpdates
		totalTrain += fr.TrainN
	}
	res.TrainN = totalTrain
	res.TestN = totalTest
	res.TrainUpdates = totalUpdates
	res.Folds = folds
	if totalTest > 0 {
		res.HitRate = float64(hits) / float64(totalTest)
		res.AvgConf = totalConf / float64(totalTest)
		res.OK = true
		res.Note = "per-family walk-forward"
	} else {
		res.Note = "no test fold produced"
		if len(notes) > 0 {
			res.Note = notes[0]
		}
	}
	stamp := "walkforward-v2-" + time.Now().Format("20060102-1504")
	m.mu.Lock()
	for fam := range byFam {
		if fs := m.families[fam]; fs != nil {
			fs.trainedAt = stamp + "-" + fam
		}
	}
	m.mu.Unlock()
	return res
}

func (m *StubModel) walkForwardOneFamily(family string, samples []TrainSample, folds int, trainRatio float64, epochs int, lr float64, reverseNewestFirst bool) WalkForwardResult {
	res := WalkForwardResult{Folds: folds}
	if len(samples) < 6 {
		res.Note = "need at least 6 samples"
		return res
	}
	ordered := append([]TrainSample{}, samples...)
	for i := range ordered {
		if ordered[i].Family == "" {
			ordered[i].Family = family
		}
	}
	if reverseNewestFirst {
		for i, j := 0, len(ordered)-1; i < j; i, j = i+1, j-1 {
			ordered[i], ordered[j] = ordered[j], ordered[i]
		}
	}
	if folds < 1 {
		folds = 1
	}
	if trainRatio <= 0.5 || trainRatio >= 0.95 {
		trainRatio = 0.75
	}
	hit, confSum, testN, updates := 0, 0.0, 0, 0
	n := len(ordered)
	foldSize := n / folds
	if foldSize < 4 {
		foldSize = n
		folds = 1
	}
	for f := 0; f < folds; f++ {
		end := (f + 1) * foldSize
		if f == folds-1 {
			end = n
		}
		chunk := ordered[:end]
		split := int(float64(len(chunk)) * trainRatio)
		if split < 3 || len(chunk)-split < 2 {
			continue
		}
		train := chunk[:split]
		test := chunk[split:]
		updates += m.BatchTrain(train, epochs, lr)
		for _, s := range test {
			pred := m.PredictFor(family, s.Features)
			confSum += pred.Confidence
			testN++
			wantLong := s.Label > 0
			wantShort := s.Label < 0
			if wantLong && pred.Label == "long" {
				hit++
			} else if wantShort && pred.Label == "short" {
				hit++
			} else if s.Label == 0 && pred.Label == "flat" {
				hit++
			}
		}
		res.TrainN += len(train)
	}
	res.TrainUpdates = updates
	res.TestN = testN
	res.Folds = folds
	if testN > 0 {
		res.HitRate = float64(hit) / float64(testN)
		res.AvgConf = confSum / float64(testN)
		res.OK = true
	} else {
		res.Note = "no test fold"
	}
	return res
}
