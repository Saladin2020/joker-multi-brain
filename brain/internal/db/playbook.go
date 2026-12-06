package db

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// Playbook is a saved agent method + outcome (analyze/paper/live audit trail).
type Playbook struct {
	ID      string         `json:"id"`
	TS      string         `json:"ts"`
	Title   string         `json:"title"`
	Mode    string         `json:"mode"` // analyze|paper|live|status
	Command string         `json:"command"`
	Method  map[string]any `json:"method,omitempty"`
	Result  map[string]any `json:"result,omitempty"`
	Outcome string         `json:"outcome"` // pending|ok|fail
	Tags    []string       `json:"tags,omitempty"`
}

func (d *DB) InsertPlaybook(p Playbook) error {
	if p.ID == "" {
		p.ID = fmt.Sprintf("pb-%d", time.Now().UnixNano())
	}
	if p.TS == "" {
		p.TS = time.Now().Format(time.RFC3339)
	}
	if p.Outcome == "" {
		p.Outcome = "pending"
	}
	mj, _ := json.Marshal(p.Method)
	rj, _ := json.Marshal(p.Result)
	tags := strings.Join(p.Tags, ",")
	_, err := d.sql.Exec(`INSERT INTO playbooks(id,ts,title,mode,command,method_json,result_json,outcome,tags)
VALUES(?,?,?,?,?,?,?,?,?)`,
		p.ID, p.TS, p.Title, p.Mode, p.Command, string(mj), string(rj), p.Outcome, tags)
	return err
}

func (d *DB) UpdatePlaybookOutcome(id, outcome string, result map[string]any) error {
	rj, _ := json.Marshal(result)
	_, err := d.sql.Exec(`UPDATE playbooks SET outcome=?, result_json=? WHERE id=?`, outcome, string(rj), id)
	return err
}

func (d *DB) ListPlaybooks(limit int) ([]Playbook, error) {
	if limit <= 0 {
		limit = 40
	}
	rows, err := d.sql.Query(`SELECT id,ts,title,mode,command,COALESCE(method_json,''),COALESCE(result_json,''),COALESCE(outcome,''),COALESCE(tags,'')
FROM playbooks ORDER BY ts DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Playbook{}
	for rows.Next() {
		var p Playbook
		var mj, rj, tags string
		if rows.Scan(&p.ID, &p.TS, &p.Title, &p.Mode, &p.Command, &mj, &rj, &p.Outcome, &tags) != nil {
			continue
		}
		_ = json.Unmarshal([]byte(mj), &p.Method)
		_ = json.Unmarshal([]byte(rj), &p.Result)
		if tags != "" {
			p.Tags = strings.Split(tags, ",")
		}
		out = append(out, p)
	}
	return out, nil
}

func (d *DB) GetPlaybook(id string) (Playbook, error) {
	var p Playbook
	var mj, rj, tags string
	err := d.sql.QueryRow(`SELECT id,ts,title,mode,command,COALESCE(method_json,''),COALESCE(result_json,''),COALESCE(outcome,''),COALESCE(tags,'')
FROM playbooks WHERE id=?`, id).Scan(&p.ID, &p.TS, &p.Title, &p.Mode, &p.Command, &mj, &rj, &p.Outcome, &tags)
	if err != nil {
		return p, err
	}
	_ = json.Unmarshal([]byte(mj), &p.Method)
	_ = json.Unmarshal([]byte(rj), &p.Result)
	if tags != "" {
		p.Tags = strings.Split(tags, ",")
	}
	return p, nil
}
