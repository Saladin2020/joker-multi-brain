package api

import (
	"encoding/json"
	"net/http"
	"strconv"

	"joker/brain/internal/engine"
)

func (s *Server) handleAgentHelp(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, s.Eng.RunAgentCommand(engine.AgentCommand{Cmd: "help"}))
}

func (s *Server) handleAgentAnalyze(w http.ResponseWriter, r *http.Request) {
	save := r.URL.Query().Get("save") == "1"
	text := r.URL.Query().Get("text")
	writeJSON(w, 200, s.Eng.RunAgentCommand(engine.AgentCommand{
		Cmd: "analyze", Text: text, SavePlaybook: save,
		Title: r.URL.Query().Get("title"),
	}))
}

func (s *Server) handleAgentCommand(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		cmd := r.URL.Query().Get("cmd")
		if cmd == "" {
			cmd = "help"
		}
		writeJSON(w, 200, s.Eng.RunAgentCommand(engine.AgentCommand{
			Cmd: cmd, Text: r.URL.Query().Get("text"),
			Symbol: r.URL.Query().Get("symbol"), Side: r.URL.Query().Get("side"),
			Title: r.URL.Query().Get("title"),
			SavePlaybook: r.URL.Query().Get("save") == "1",
		}))
		return
	}
	if r.Method != http.MethodPost {
		writeJSON(w, 405, map[string]any{"ok": false, "error": "use GET or POST"})
		return
	}
	var body engine.AgentCommand
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, 400, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, 200, s.Eng.RunAgentCommand(body))
}

func (s *Server) handleAgentPlaybooks(w http.ResponseWriter, r *http.Request) {
	limit := 40
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			limit = n
		}
	}
	if r.Method == http.MethodPost {
		var body engine.AgentCommand
		_ = json.NewDecoder(r.Body).Decode(&body)
		body.Cmd = "playbook.save"
		writeJSON(w, 200, s.Eng.RunAgentCommand(body))
		return
	}
	writeJSON(w, 200, s.Eng.RunAgentCommand(engine.AgentCommand{Cmd: "playbook.list", Limit: limit}))
}
