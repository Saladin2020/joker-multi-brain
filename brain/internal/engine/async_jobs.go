package engine

import (
	"fmt"
	"log"

	"joker/brain/internal/backtest"
	"joker/brain/internal/ml"
)

const (
	jobBacktest = "backtest"
	jobTrain    = "train"
)

// JobStatus returns progress for a named job.
func (e *Engine) JobStatus(kind string) JobProgress {
	if e.jobs == nil {
		return JobProgress{Kind: kind, Message: "idle"}
	}
	return e.jobs.snapshot(kind)
}

// StartBacktest runs multi-pair backtest in background.
func (e *Engine) StartBacktest() map[string]any {
	if e.jobs != nil && e.jobs.isRunning(jobBacktest) {
		return map[string]any{"ok": true, "started": false, "already_running": true, "status": e.JobStatus(jobBacktest)}
	}
	returns := e.mem.GetReturns()
	s := e.GetSettings()
	cost := s.BacktestCostBps
	if cost <= 0 {
		cost = 2.5
	}
	// estimate pair count
	total := 0
	for _, p := range [][2]string{
		{"EURUSD", "GBPUSD"}, {"AUDUSD", "NZDUSD"}, {"USDCHF", "USDJPY"},
		{"EURJPY", "GBPJPY"}, {"USDCAD", "USDCHF"}, {"EURUSD", "EURJPY"},
	} {
		ra, okA := returns[p[0]]
		rb, okB := returns[p[1]]
		if okA && okB && len(ra) >= 20 && len(rb) >= 20 {
			total++
		}
	}
	if total == 0 {
		total = 1
	}
	if !e.jobs.begin(jobBacktest, total, 0, false, "starting") {
		return map[string]any{"ok": true, "started": false, "already_running": true, "status": e.JobStatus(jobBacktest)}
	}
	go func() {
		e.jobs.update(jobBacktest, func(j *JobProgress) {
			j.Phase = "running"
			j.Message = "parallel pairs"
		})
		rep := backtest.RunMultiPairsProgress(returns, backtest.Config{
			ZEnter: s.ZEnter, ZExit: s.ZExit, Lookback: s.CorrLookback, CostBps: cost,
		}, e.model, func(delta int, pair string) {
			e.jobs.update(jobBacktest, func(j *JobProgress) {
				j.Done += delta
				j.Current = []string{pair}
				j.Message = "pair " + pair
				j.Phase = "running"
			})
		})
		if e.database != nil {
			_ = e.database.SaveBacktest(rep)
		}
		result := map[string]any{"ok": rep.OK, "report": rep}
		errMsg := ""
		if !rep.OK {
			errMsg = rep.Note
		}
		log.Printf("backtest parallel done ok=%v trades=%d", rep.OK, rep.Trades)
		e.jobs.finish(jobBacktest, result, errMsg)
	}()
	return map[string]any{"ok": true, "started": true, "status": e.JobStatus(jobBacktest)}
}

// StartWalkForwardTrain runs per-family walk-forward in background.
func (e *Engine) StartWalkForwardTrain() map[string]any {
	if e.jobs != nil && e.jobs.isRunning(jobTrain) {
		return map[string]any{"ok": true, "started": false, "already_running": true, "status": e.JobStatus(jobTrain)}
	}
	if e.database == nil {
		return map[string]any{"ok": false, "error": "db not ready"}
	}
	samples, err := e.database.ListMLSamples(5000)
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	train := make([]ml.TrainSample, 0, len(samples))
	famSet := map[string]bool{}
	for _, s := range samples {
		feat := ml.Features{
			ZScore: s.ZScore, CorrBreak: s.CorrBreak, ArbBps: s.ArbBps,
			Ret: s.Ret, NewsNear: s.NewsNear, Spread: s.Spread,
		}
		if f, ok := ml.UnmarshalFeatures(s.FeaturesJSON); ok {
			feat = f
		}
		fam := s.Family
		if fam == "" {
			fam = familyFromSource(s.Source)
		}
		famSet[fam] = true
		train = append(train, ml.TrainSample{Features: feat, Label: s.Label, Family: fam})
	}
	total := len(famSet)
	if total == 0 {
		total = 1
	}
	if !e.jobs.begin(jobTrain, total, 0, false, "starting") {
		return map[string]any{"ok": true, "started": false, "already_running": true, "status": e.JobStatus(jobTrain)}
	}
	go func() {
		e.jobs.update(jobTrain, func(j *JobProgress) {
			j.Phase = "training"
			j.Message = "walk-forward parallel families"
		})
		res := e.model.WalkForwardTrainProgress(train, 3, 0.75, 20, 0.04, true, func(fam string, fr ml.WalkForwardResult) {
			e.jobs.update(jobTrain, func(j *JobProgress) {
				j.Done++
				j.Current = []string{fam}
				j.Message = fmt.Sprintf("%s hit=%.0f%%", fam, fr.HitRate*100)
				j.Phase = "family " + fam
			})
		})
		st := e.GetSettings()
		out := enrichWalkForwardResult(res, st.WalkForwardMinHit, 12)
		out["model"] = e.model.Info()
		e.cfgMu.Lock()
		e.lastWF = out
		e.cfgMu.Unlock()
		if e.modelPath != "" {
			_ = e.model.Save(e.modelPath)
		}
		passed, _ := out["passed"].(bool)
		errMsg := ""
		if !res.OK {
			errMsg = res.Note
			if errMsg == "" {
				errMsg = "train failed"
			}
		} else if !passed {
			errMsg = fmt.Sprintf("walk-forward below bar hit=%.0f%% min=%.0f%%", res.HitRate*100, st.WalkForwardMinHit*100)
		}
		log.Printf("train parallel done ok=%v passed=%v updates=%d hit=%.0f%%", res.OK, passed, res.TrainUpdates, res.HitRate*100)
		e.jobs.finish(jobTrain, map[string]any{
			"ok": res.OK, "passed": passed, "updates": res.TrainUpdates, "walk_forward": out, "model": e.model.Info(),
		}, errMsg)
	}()
	return map[string]any{"ok": true, "started": true, "families": total, "status": e.JobStatus(jobTrain)}
}
