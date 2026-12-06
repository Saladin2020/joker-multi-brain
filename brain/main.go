package main

import (
	"embed"
	"flag"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"joker/brain/internal/api"
	"joker/brain/internal/db"
	"joker/brain/internal/engine"
	"joker/brain/internal/ml"
	"joker/brain/internal/news"
	"joker/brain/internal/store"
)

//go:embed web/*
var webEmbed embed.FS

func main() {
	addr := flag.String("addr", "127.0.0.1:8080", "dashboard listen address")
	common := flag.String("common", defaultCommonFiles(), "MT4 Common\\Files directory")
	project := flag.String("project", defaultProjectRoot(), "joker project root")
	allowTrade := flag.Bool("allow-trade", true, "allow brain to emit buy/sell")
	evalMs := flag.Int("eval-ms", 2000, "brain evaluation interval ms")
	fetchNews := flag.Bool("fetch-news", true, "fetch Forex Factory calendar on startup")
	flag.Parse()

	shared := filepath.Join(*project, "shared")
	newsPath := filepath.Join(*project, "data", "news", "calendar.json")
	modelPath := filepath.Join(*project, "data", "ml", "model.json")
	_ = os.MkdirAll(shared, 0o755)
	_ = os.MkdirAll(filepath.Join(*project, "logs"), 0o755)
	_ = os.MkdirAll(filepath.Join(*project, "data", "ml"), 0o755)
	_ = os.MkdirAll(filepath.Join(*project, "data", "news"), 0o755)

	paths := store.DefaultPaths(*common, shared)
	log.Printf("IPC data dir: %s", paths.DataDir)
	log.Printf("news file: %s", newsPath)

	sqlDB, err := db.Open(db.DefaultPath(*project))
	if err != nil {
		log.Fatalf("sqlite: %v", err)
	}
	defer sqlDB.Close()
	log.Printf("sqlite: %s", db.DefaultPath(*project))

	mem := store.NewMemory()
	model := ml.NewStub()
	if err := model.Load(modelPath); err != nil {
		log.Printf("ml model load: %v (using prior)", err)
	} else {
		log.Printf("ml model loaded from %s", modelPath)
	}

	eng := engine.New(engine.Config{
		Paths:           paths,
		NewsPath:        newsPath,
		EvalEvery:       time.Duration(*evalMs) * time.Millisecond,
		MinArbBps:       3.0,
		CorrLookback:    40,
		CorrBaseline:    0.85,
		CorrBreakDelta:  0.20,
		ZEnter:          2.0,
		NewsWindowMin:   30,
		MinMLConfidence: 0.55,
		AllowTrade:      *allowTrade,
	}, mem, model)
	eng.SetDB(sqlDB)
	eng.SetModelPath(modelPath)
	eng.SetNewsFeed(news.DefaultFeedURL)
	eng.SetReturnsCache(filepath.Join(*project, "data", "returns_cache.json"))

	settingsPath := filepath.Join(*project, "data", "settings.json")
	if err := eng.LoadSettingsFile(settingsPath); err != nil {
		log.Printf("settings: using defaults (%v)", err)
	} else {
		log.Printf("settings loaded: %s", settingsPath)
	}

	if *fetchNews {
		if cal, err := eng.FetchNews(); err != nil {
			log.Printf("startup news fetch: %v", err)
		} else {
			log.Printf("startup news: %d events", len(cal.Events))
		}
	}

	eng.Start()
	defer eng.Stop()

	webRoot, err := fs.Sub(webEmbed, "web")
	if err != nil {
		log.Fatal(err)
	}
	srv := api.New(eng, http.FS(webRoot))
	log.Printf("Joker Brain dashboard → http://%s", *addr)
	log.Fatal(http.ListenAndServe(*addr, srv.Mux))
}

func defaultProjectRoot() string {
	exe, err := os.Getwd()
	if err != nil {
		return "."
	}
	base := filepath.Base(exe)
	if base == "brain" {
		return filepath.Dir(exe)
	}
	if _, err := os.Stat(filepath.Join(exe, "JokerMultiBrain.mq4")); err == nil {
		return exe
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(exe), "JokerMultiBrain.mq4")); err == nil {
		return filepath.Dir(exe)
	}
	return exe
}

func defaultCommonFiles() string {
	home, err := os.UserConfigDir()
	if err != nil {
		home = os.Getenv("APPDATA")
	}
	return filepath.Join(home, "MetaQuotes", "Terminal", "Common", "Files")
}
