package engine

import (
	"log"
	"math"
	"strings"
	"time"

	"joker/brain/internal/db"
	"joker/brain/internal/ml"
	"joker/brain/internal/pairslab"
	"joker/brain/internal/shadowlab"
)

const (
	jobLabLearn   = "lab_learn"
	jobPairsLearn = "pairs_learn"
)

// learnBatch is offline ML work deferred after backfill persist so tick never waits on it.
type learnBatch struct {
	kind   string // "shadow" | "pairs"
	st     Settings
	shadow []shadowlab.ClosedTrade
	pairs  []pairslab.ClosedTrade
	feats  []string // parallel to shadow or pairs
}

func (e *Engine) startLearnWorker() {
	if e.learnCh == nil {
		e.learnCh = make(chan learnBatch, 4)
	}
	go e.learnWorker()
}

func (e *Engine) enqueueShadowLearn(st Settings, trades []shadowlab.ClosedTrade, feats []string) {
	if len(trades) == 0 || e.learnCh == nil {
		return
	}
	// copy so caller can reuse buffers
	cp := append([]shadowlab.ClosedTrade(nil), trades...)
	fj := append([]string(nil), feats...)
	select {
	case e.learnCh <- learnBatch{kind: "shadow", st: st, shadow: cp, feats: fj}:
	case <-e.stopCh:
	}
}

func (e *Engine) enqueuePairsLearn(st Settings, trades []pairslab.ClosedTrade, feats []string) {
	if len(trades) == 0 || e.learnCh == nil {
		return
	}
	cp := append([]pairslab.ClosedTrade(nil), trades...)
	fj := append([]string(nil), feats...)
	select {
	case e.learnCh <- learnBatch{kind: "pairs", st: st, pairs: cp, feats: fj}:
	case <-e.stopCh:
	}
}

func (e *Engine) learnWorker() {
	for {
		select {
		case <-e.stopCh:
			return
		case batch, ok := <-e.learnCh:
			if !ok {
				return
			}
			switch batch.kind {
			case "shadow":
				e.runShadowLearnBatch(batch)
			case "pairs":
				e.runPairsLearnBatch(batch)
			}
		}
	}
}

func (e *Engine) runShadowLearnBatch(batch learnBatch) {
	n := len(batch.shadow)
	if n == 0 {
		return
	}
	if e.jobs != nil {
		_ = e.jobs.begin(jobLabLearn, n, 0, false, "online learn")
	}
	e.consolef("busy", "lab_learn", "เริ่ม online learn %d ไม้ (background)", n)

	// cache best exit profile per indicator once (avoids N DB hits)
	bestProf := map[string]string{}
	if batch.st.ShadowLearnBestProf && e.database != nil {
		for _, tr := range batch.shadow {
			if _, ok := bestProf[tr.Indicator]; ok {
				continue
			}
			bestProf[tr.Indicator] = "mid"
			if be, _ := e.database.BestShadowExit(tr.Indicator, 12); be.OK && be.Profile != "" {
				bestProf[tr.Indicator] = be.Profile
			}
		}
	}

	const chunk = 80
	samples := make([]db.MLSampleInsert, 0, chunk)
	done := 0
	for i, tr := range batch.shadow {
		fj := ""
		if i < len(batch.feats) {
			fj = batch.feats[i]
		}
		if fj == "" {
			fj = ml.MarshalFeatures(tr.Features)
		}
		if samp, ok := e.shadowLearnApply(batch.st, tr, fj, bestProf); ok {
			samples = append(samples, samp)
		}
		done++
		if len(samples) >= chunk {
			if e.database != nil {
				_ = e.database.InsertMLSamplesBatch(samples)
			}
			samples = samples[:0]
			time.Sleep(15 * time.Millisecond)
		}
		if e.jobs != nil && (done%40 == 0 || done == n) {
			e.jobs.update(jobLabLearn, func(j *JobProgress) {
				j.Done = done
				j.Total = n
				j.Phase = "learning"
				j.Message = "online learn"
			})
		}
		if done%chunk == 0 {
			time.Sleep(8 * time.Millisecond)
		}
	}
	if len(samples) > 0 && e.database != nil {
		_ = e.database.InsertMLSamplesBatch(samples)
	}
	if e.modelPath != "" && e.model != nil {
		_ = e.model.Save(e.modelPath)
	}
	out := map[string]any{"ok": true, "learned": n, "note_th": "lab learn background เสร็จ"}
	if e.jobs != nil {
		e.jobs.finish(jobLabLearn, out, "")
	}
	e.consolef("ok", "lab_learn", "เรียนเสร็จ %d ไม้", n)
	// Rescore off the learn job so SQLite frees for tick/decide immediately.
	go func() {
		e.setActivity("policy_rescore", "retag after learn")
		defer e.clearActivityIf("policy_rescore")
		if nRescore, err := e.RescoreShadowPolicyPicks(); err != nil {
			log.Printf("shadow policy rescore after learn: %v", err)
		} else if nRescore > 0 {
			log.Printf("shadow policy rescore after learn: %d legs", nRescore)
			e.consolef("ok", "policy", "retag หลัง learn %d ขา", nRescore)
		}
	}()
}

func (e *Engine) shadowLearnApply(st Settings, tr shadowlab.ClosedTrade, fj string, bestProf map[string]string) (db.MLSampleInsert, bool) {
	var zero db.MLSampleInsert
	if e.model == nil || tr.ProfitBps == 0 {
		return zero, false
	}
	if st.ShadowLearnBiasOnly && tr.BiasSide != "" && !strings.EqualFold(tr.Side, tr.BiasSide) {
		return zero, false
	}
	if st.ShadowLearnBestProf {
		want := "mid"
		if bestProf != nil {
			if p, ok := bestProf[tr.Indicator]; ok {
				want = p
			}
		}
		if tr.Profile != want && tr.Profile != "mid" {
			return zero, false
		}
	}
	label := 0.0
	if tr.ProfitBps > 0 {
		if tr.Side == "buy" {
			label = 1
		} else {
			label = -1
		}
	} else {
		if tr.Side == "buy" {
			label = -1
		} else {
			label = 1
		}
	}
	fam := shadowlab.MLFamily(tr.Indicator)
	lr := st.ShadowLearnLR
	if lr <= 0 {
		lr = 0.015
	}
	maxAge := float64(st.ShadowLearnMaxAgeDays)
	if maxAge <= 0 {
		maxAge = 28
	}
	if t, err := time.Parse(time.RFC3339, tr.ExitTS); err == nil {
		ageDays := time.Since(t).Hours() / 24.0
		if !ml.RecencyLearnOK(ageDays, maxAge) {
			return zero, false
		}
		lr = ml.AgeScaledLR(lr, ageDays)
	}
	e.model.OnlineUpdateFor(fam, tr.Features, label, lr)
	return db.MLSampleInsert{
		Label: label, ZScore: tr.Features.ZScore, CorrBreak: tr.Features.CorrBreak, ArbBps: tr.Features.ArbBps,
		Ret: tr.Features.Ret, NewsNear: tr.Features.NewsNear, Spread: tr.Features.Spread, Profit: tr.ProfitBps,
		Source: "shadow_" + tr.Indicator, Family: fam, FeaturesJSON: fj,
	}, true
}

func (e *Engine) runPairsLearnBatch(batch learnBatch) {
	n := len(batch.pairs)
	if n == 0 {
		return
	}
	if e.jobs != nil {
		_ = e.jobs.begin(jobPairsLearn, n, 0, false, "pairs online learn")
	}
	e.consolef("busy", "pairs_learn", "เริ่ม pairs learn %d ไม้ (background)", n)

	const chunk = 80
	samples := make([]db.MLSampleInsert, 0, chunk)
	done := 0
	for i, tr := range batch.pairs {
		fj := ""
		if i < len(batch.feats) {
			fj = batch.feats[i]
		}
		if fj == "" {
			fj = ml.MarshalFeatures(tr.Features)
		}
		if samp, ok := e.pairsLearnApply(batch.st, tr, fj); ok {
			samples = append(samples, samp)
		}
		done++
		if len(samples) >= chunk {
			if e.database != nil {
				_ = e.database.InsertMLSamplesBatch(samples)
			}
			samples = samples[:0]
			time.Sleep(15 * time.Millisecond)
		}
		if e.jobs != nil && (done%40 == 0 || done == n) {
			e.jobs.update(jobPairsLearn, func(j *JobProgress) {
				j.Done = done
				j.Total = n
				j.Phase = "learning"
				j.Message = "pairs online learn"
			})
		}
		if done%chunk == 0 {
			time.Sleep(8 * time.Millisecond)
		}
	}
	if len(samples) > 0 && e.database != nil {
		_ = e.database.InsertMLSamplesBatch(samples)
	}
	if e.modelPath != "" && e.model != nil {
		_ = e.model.Save(e.modelPath)
	}
	out := map[string]any{"ok": true, "learned": n, "note_th": "pairs learn background เสร็จ"}
	if e.jobs != nil {
		e.jobs.finish(jobPairsLearn, out, "")
	}
	e.consolef("ok", "pairs_learn", "เรียนเสร็จ %d ไม้", n)
}

func (e *Engine) pairsLearnApply(st Settings, tr pairslab.ClosedTrade, fj string) (db.MLSampleInsert, bool) {
	var zero db.MLSampleInsert
	if e.model == nil || tr.ProfitBps == 0 {
		return zero, false
	}
	label := 0.0
	longSpread := strings.EqualFold(tr.Side, "long_spread")
	if tr.ProfitBps > 0 {
		if longSpread {
			label = 1
		} else {
			label = -1
		}
	} else {
		if longSpread {
			label = -1
		} else {
			label = 1
		}
	}
	lr := st.StatArbLearnLR
	if lr <= 0 {
		lr = 0.045
	}
	lr *= 0.85
	mag := math.Abs(tr.ProfitBps) / 12.0
	if mag < 0.6 {
		mag = 0.6
	}
	if mag > 2.2 {
		mag = 2.2
	}
	if tr.ProfitBps < 0 {
		mag *= 1.1
	}
	lrEff := lr * mag
	maxAge := float64(st.ShadowLearnMaxAgeDays)
	if maxAge <= 0 {
		maxAge = 28
	}
	if t, err := time.Parse(time.RFC3339, tr.ExitTS); err == nil {
		ageDays := time.Since(t).Hours() / 24.0
		if !ml.RecencyLearnOK(ageDays, maxAge) {
			return zero, false
		}
		lrEff = ml.AgeScaledLR(lrEff, ageDays)
	}
	e.model.OnlineUpdateFor(ml.FamilyMRArb, tr.Features, label, lrEff)
	return db.MLSampleInsert{
		Label: label, ZScore: tr.Features.ZScore, CorrBreak: tr.Features.CorrBreak, ArbBps: tr.Features.ArbBps,
		Ret: tr.Features.Ret, NewsNear: tr.Features.NewsNear, Spread: tr.Features.Spread, Profit: tr.ProfitBps,
		Source: "pairs_lab_" + tr.Key, Family: ml.FamilyMRArb, FeaturesJSON: fj,
	}, true
}
