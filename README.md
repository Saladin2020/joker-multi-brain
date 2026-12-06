# Joker Multi-Brain

MQL4 multi-symbol EA + Go Brain + localhost dashboard

## Features (1–9)

1. **ML** — logistic model with online learning from closed trades + batch train from SQLite (`data/ml/model.json`)
2. **News auto** — fetch FF calendar feed on start / every 6h / dashboard **Reload News**
3. **Exits** — Brain closes on z mean-revert / arb edge gone; EA local **time-stop**
4. **Learn from P/L** — `trade_results.jsonl` → online update + `ml_samples`
5. **Backtest** — paper pairs mean-reversion on rolling returns (`Run Backtest`)
6. **Notional basket lots** — triangle/pairs lots balanced by contract notional
7. **Reload news API** — `/api/news/reload` + button
8. **Test Buy** — SweetAlert confirm → real min-lot `OrderSend`
9. **SQLite** — `data/joker.db` for decisions, trades, ml_samples, backtests

## Charts (dashboard)

- `/api/charts` → Price M5 (indexed), Z-score EURUSD/GBPUSD, Backtest equity
- ต้องมี `history.json` ที่มี `closes[]` จาก EA เวอร์ชันล่าสุด

## History continuity (หลังออฟไลน์)

- EA เขียน `history.json` (M5 ~120 แท่ง) ตอน **start** และเมื่อ **gap ≥ 10 นาที**
- Brain seed returns/correlation จากไฟล์นี้ + เก็บ `data/returns_cache.json` สำรอง
- Dashboard แสดง **History bars**

## Run Brain

```powershell
.\scripts\run-brain.ps1
```

หรือ:

```powershell
cd brain
go build -o joker-brain.exe .
.\joker-brain.exe -addr 127.0.0.1:8080
```

Watchdog (auto-restart): `.\scripts\watch-brain.ps1`

Dashboard: http://127.0.0.1:8080

New installs default to **paper_mode=true** (shadow only). Existing `settings.json` is unchanged.

## Alerts

Settings → enable Discord/Telegram. Fires on daily halt, equity drawdown %, and local EOD summary hour.

## History sync

Brain writes `sync_request.json` → EA dumps closed magic trades (last 2 days) to `trade_sync.json` → Brain upserts journal/calendar.

## MT4 EA

Compile `JokerMultiBrain.mq4`, attach one chart (M5), enable AutoTrading.

IPC: `%APPDATA%\MetaQuotes\Terminal\Common\Files\joker\`

## API

| Endpoint | Purpose |
|----------|---------|
| `/api/ping-ea` | IPC ping (no trade) |
| `/api/test-trade?confirm=1&side=buy` | real min-lot test |
| `/api/news/reload` | fetch/reload calendar |
| `/api/ml/train` | walk-forward train from samples |
| `/api/ml/learn-journal` | online update mr_arb + directional from journal |
| `/api/lab` | Indicator Shadow Lab stats (RSI/EMA/Sto dual-side) |
| `/api/lab/promote?indicator=` | lab → candidate → live |
| `/api/backtest?run=1` | run paper backtest |

Use **DEMO** for Test Buy.
