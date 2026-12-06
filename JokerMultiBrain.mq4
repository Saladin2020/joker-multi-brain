//+------------------------------------------------------------------+
//|                                            JokerMultiBrain.mq4   |
//| Multi-symbol EA: arb/correlation/news signals via local Brain    |
//| Risk management + JSON decision logs for localhost dashboard     |
//+------------------------------------------------------------------+
#property copyright "Joker Multi-Brain"
#property version   "1.00"
#property strict

//--- inputs (โครงสร้างเท่านั้น — risk/conf/allow ปรับที่ Dashboard Settings)
input string InpSymbols          = "EURUSDm,GBPUSDm,USDJPYm,AUDUSDm,USDCADm,USDCHFm,EURJPYm,EURGBPm";
input int    InpMagic            = 240319;
input int    InpMaxTradesTotal   = 8;
input int    InpMaxTradesSymbol  = 2;
input int    InpSlippage         = 30;
input bool   InpLogDecisions     = true;
input int    InpPollSeconds      = 2;        // poll brain signal file
input int    InpDefaultSLPoints  = 300;
input int    InpDefaultTPPoints  = 450;
input bool   InpBasketRollback   = true;     // close opened legs if basket incomplete
input bool   InpExportClosed     = true;     // write trade_results.jsonl for ML
input int    InpHistoryBars      = 300;      // M5 bars to dump on start/reconnect (lab backfill)

#define MAX_SYMBOLS 32
#define FILE_PREFIX "joker\\"

string   g_symbols[MAX_SYMBOLS];
int      g_symbolCount = 0;
datetime g_lastPoll = 0;
datetime g_dayStart = 0;
double   g_dayStartEquity = 0;
bool     g_haltedDaily = false;
int      g_signalSeq = 0;
string   g_lastSignalFp = "";
int      g_lastHistoryTicket = 0;
datetime g_lastSeenServerTime = 0;
datetime g_lastHistoryDump = 0;

// จาก Dashboard settings.json เท่านั้น (ค่าเริ่มต้นจนกว่าจะโหลดไฟล์)
double   g_webMinConf = 0.55;
int      g_webMaxSpread = 40;
double   g_webRiskPct = 0.5;
double   g_webMaxDaily = 2.0;
double   g_webMaxHeat = 5.0;
int      g_webMaxHold = 240;
int      g_webAllowTrading = 1;
int      g_webAllowBasket = 1;
int      g_webAllowTest = 1;

//+------------------------------------------------------------------+
int OnInit()
{
   g_symbolCount = ParseSymbols(InpSymbols);
   if(g_symbolCount <= 0)
   {
      Print("JokerMultiBrain: no symbols parsed");
      return INIT_FAILED;
   }

   for(int i = 0; i < g_symbolCount; i++)
   {
      if(!SymbolSelect(g_symbols[i], true))
         Print("WARN: cannot select ", g_symbols[i]);
   }

   ResetDailyIfNeeded();
   FolderCreate(FILE_PREFIX, FILE_COMMON);
   WriteStatus("init", "EA started", "");
   LogDecision("lifecycle", "init", "", 0, "skip",
               "EA initialized", InpSymbols, 0, 0, 0, CurrentHeatPct(), "");

   // pull M5 history so Brain can seed corr/ML after offline
   WriteHistoryBars("startup");
   WriteMarketSnapshot();
   g_lastSeenServerTime = TimeCurrent();

   EventSetTimer(MathMax(1, InpPollSeconds));
   Print("JokerMultiBrain ready. symbols=", g_symbolCount, " magic=", InpMagic,
         " history_bars=", InpHistoryBars);
   return INIT_SUCCEEDED;
}

//+------------------------------------------------------------------+
void OnDeinit(const int reason)
{
   EventKillTimer();
   WriteStatus("stopped", "EA deinit", IntegerToString(reason));
   LogDecision("lifecycle", "deinit", "", 0, "skip",
               "EA stopped reason=" + IntegerToString(reason),
               "", 0, 0, 0, CurrentHeatPct(), "");
}

//+------------------------------------------------------------------+
void OnTick()
{
   ResetDailyIfNeeded();
   WriteMarketSnapshot();
}

//+------------------------------------------------------------------+
void OnTimer()
{
   LoadWebSettings();
   ResetDailyIfNeeded();
   if(g_haltedDaily)
   {
      WriteStatus("halted", "daily loss limit", DoubleToString(EffMaxDailyLoss(), 2));
      return;
   }

   // reconnect / gap detection → refresh historical bars for continuity
   datetime now = TimeCurrent();
   if(g_lastSeenServerTime > 0)
   {
      int gapSec = (int)(now - g_lastSeenServerTime);
      if(gapSec >= 600) // >= 10 minutes offline/gap
      {
         WriteHistoryBars("reconnect_gap_" + IntegerToString(gapSec));
         WriteStatus("history", "dumped after gap", IntegerToString(gapSec));
      }
   }
   // also honor Brain request file
   if(FileIsExist(FILE_PREFIX + "history_request.json", FILE_COMMON))
   {
      WriteHistoryBars("brain_request");
      FileDelete(FILE_PREFIX + "history_request.json", FILE_COMMON);
   }

   g_lastSeenServerTime = now;
   CheckLocalTimeStop();
   if(InpExportClosed) ExportClosedTrades();
   ProcessHistorySyncRequest();
   WriteMarketSnapshot();
   ProcessBrainSignal();
}

//+------------------------------------------------------------------+
int ParseSymbols(const string csv)
{
   int count = 0;
   string parts[];
   int n = StringSplit(csv, ',', parts);
   for(int i = 0; i < n && count < MAX_SYMBOLS; i++)
   {
      string s = parts[i];
      StringTrimLeft(s);
      StringTrimRight(s);
      if(StringLen(s) > 0)
      {
         g_symbols[count] = s;
         count++;
      }
   }
   return count;
}

//+------------------------------------------------------------------+
void ResetDailyIfNeeded()
{
   datetime now = TimeCurrent();
   MqlDateTime dt;
   TimeToStruct(now, dt);
   datetime start = now - dt.hour * 3600 - dt.min * 60 - dt.sec;
   if(g_dayStart != start)
   {
      g_dayStart = start;
      g_dayStartEquity = AccountEquity();
      g_haltedDaily = false;
   }

   if(g_dayStartEquity <= 0) g_dayStartEquity = AccountEquity();
   double ddPct = 100.0 * (g_dayStartEquity - AccountEquity()) / g_dayStartEquity;
   if(ddPct >= EffMaxDailyLoss())
      g_haltedDaily = true;
}

//+------------------------------------------------------------------+
double CurrentHeatPct()
{
   double heatMoney = 0;
   for(int i = OrdersTotal() - 1; i >= 0; i--)
   {
      if(!OrderSelect(i, SELECT_BY_POS, MODE_TRADES)) continue;
      if(OrderMagicNumber() != InpMagic) continue;
      if(OrderSymbol() == "") continue;
      double sl = OrderStopLoss();
      double open = OrderOpenPrice();
      double lots = OrderLots();
      double risk = 0;
      if(sl > 0)
      {
         double point = MarketInfo(OrderSymbol(), MODE_POINT);
         double tickValue = MarketInfo(OrderSymbol(), MODE_TICKVALUE);
         double tickSize = MarketInfo(OrderSymbol(), MODE_TICKSIZE);
         if(point > 0 && tickSize > 0)
         {
            double dist = MathAbs(open - sl);
            risk = (dist / tickSize) * tickValue * lots;
         }
      }
      else
      {
         // approximate with default SL distance
         double point = MarketInfo(OrderSymbol(), MODE_POINT);
         double tickValue = MarketInfo(OrderSymbol(), MODE_TICKVALUE);
         double tickSize = MarketInfo(OrderSymbol(), MODE_TICKSIZE);
         if(point > 0 && tickSize > 0)
            risk = (InpDefaultSLPoints * point / tickSize) * tickValue * lots;
      }
      heatMoney += risk;
   }
   if(AccountEquity() <= 0) return 0;
   return 100.0 * heatMoney / AccountEquity();
}

double EffMinConf() { return g_webMinConf; }
int    EffMaxSpread() { return g_webMaxSpread; }
double EffRiskPct() { return g_webRiskPct; }
double EffMaxDailyLoss() { return g_webMaxDaily; }
double EffMaxHeat() { return g_webMaxHeat; }
int    EffMaxHold() { return g_webMaxHold; }
bool   EffAllowTrading() { return (g_webAllowTrading == 1); }
bool   EffAllowBasket() { return (g_webAllowBasket == 1); }
bool   EffAllowTest() { return (g_webAllowTest == 1); }

//+------------------------------------------------------------------+
int CountTradesTotal()
{
   int c = 0;
   for(int i = OrdersTotal() - 1; i >= 0; i--)
   {
      if(!OrderSelect(i, SELECT_BY_POS, MODE_TRADES)) continue;
      if(OrderMagicNumber() == InpMagic) c++;
   }
   return c;
}

//+------------------------------------------------------------------+
int CountTradesSymbol(const string sym)
{
   int c = 0;
   for(int i = OrdersTotal() - 1; i >= 0; i--)
   {
      if(!OrderSelect(i, SELECT_BY_POS, MODE_TRADES)) continue;
      if(OrderMagicNumber() != InpMagic) continue;
      if(OrderSymbol() == sym) c++;
   }
   return c;
}

//+------------------------------------------------------------------+
bool SpreadOk(const string sym)
{
   double spread = MarketInfo(sym, MODE_SPREAD);
   return (spread > 0 && spread <= EffMaxSpread());
}

//+------------------------------------------------------------------+
double CalcLot(const string sym, const int slPoints)
{
   double equity = AccountEquity();
   double riskMoney = equity * EffRiskPct() / 100.0;
   double tickValue = MarketInfo(sym, MODE_TICKVALUE);
   double tickSize  = MarketInfo(sym, MODE_TICKSIZE);
   double point     = MarketInfo(sym, MODE_POINT);
   double minLot    = MarketInfo(sym, MODE_MINLOT);
   double maxLot    = MarketInfo(sym, MODE_MAXLOT);
   double lotStep   = MarketInfo(sym, MODE_LOTSTEP);

   if(tickValue <= 0 || tickSize <= 0 || point <= 0 || slPoints <= 0)
      return minLot;

   double moneyPerLot = (slPoints * point / tickSize) * tickValue;
   if(moneyPerLot <= 0) return minLot;

   double lots = riskMoney / moneyPerLot;
   lots = MathFloor(lots / lotStep) * lotStep;
   if(lots < minLot) lots = minLot;
   if(lots > maxLot) lots = maxLot;
   return NormalizeDouble(lots, 2);
}

//+------------------------------------------------------------------+
bool PortfolioAllowsNew()
{
   if(CountTradesTotal() >= InpMaxTradesTotal) return false;
   if(CurrentHeatPct() >= EffMaxHeat()) return false;
   return true;
}

//+------------------------------------------------------------------+
void WriteMarketSnapshot()
{
   string path = FILE_PREFIX + "market.json";
   int h = FileOpen(path, FILE_WRITE|FILE_TXT|FILE_COMMON|FILE_ANSI);
   if(h == INVALID_HANDLE) return;

   string body = "{";
   body += "\"ts\":\"" + TimeToStr(TimeCurrent(), TIME_DATE|TIME_SECONDS) + "\",";
   body += "\"server_time\":" + IntegerToString((int)TimeCurrent()) + ",";
   body += "\"equity\":" + DoubleToString(AccountEquity(), 2) + ",";
   body += "\"balance\":" + DoubleToString(AccountBalance(), 2) + ",";
   body += "\"heat_pct\":" + DoubleToString(CurrentHeatPct(), 4) + ",";
   body += "\"open_trades\":" + IntegerToString(CountTradesTotal()) + ",";
   body += "\"halted_daily\":" + (g_haltedDaily ? "true" : "false") + ",";
   body += "\"symbols\":[";

   for(int i = 0; i < g_symbolCount; i++)
   {
      string sym = g_symbols[i];
      double bid = MarketInfo(sym, MODE_BID);
      double ask = MarketInfo(sym, MODE_ASK);
      double spr = MarketInfo(sym, MODE_SPREAD);
      double point = MarketInfo(sym, MODE_POINT);
      double c0 = iClose(sym, PERIOD_M5, 0);
      double c1 = iClose(sym, PERIOD_M5, 1);
      double ret = 0;
      if(c1 > 0) ret = (c0 - c1) / c1;

      if(i > 0) body += ",";
      body += "{";
      body += "\"symbol\":\"" + sym + "\",";
      body += "\"bid\":" + DoubleToString(bid, (int)MarketInfo(sym, MODE_DIGITS)) + ",";
      body += "\"ask\":" + DoubleToString(ask, (int)MarketInfo(sym, MODE_DIGITS)) + ",";
      body += "\"spread\":" + DoubleToString(spr, 1) + ",";
      body += "\"point\":" + DoubleToString(point, 8) + ",";
      body += "\"ret_m5\":" + DoubleToString(ret, 8) + ",";
      body += "\"trades\":" + IntegerToString(CountTradesSymbol(sym)) + ",";
      body += "\"swap_long\":" + DoubleToString(MarketInfo(sym, MODE_SWAPLONG), 4) + ",";
      body += "\"swap_short\":" + DoubleToString(MarketInfo(sym, MODE_SWAPSHORT), 4);
      body += "}";
   }
   body += "],\"positions\":[";
   bool firstPos = true;
   for(int p = OrdersTotal() - 1; p >= 0; p--)
   {
      if(!OrderSelect(p, SELECT_BY_POS, MODE_TRADES)) continue;
      if(OrderMagicNumber() != InpMagic) continue;
      if(!firstPos) body += ",";
      firstPos = false;
      string side = (OrderType() == OP_BUY) ? "buy" : "sell";
      string strat = ResolveStrategyComment(OrderComment());
      body += "{";
      body += "\"ticket\":" + IntegerToString(OrderTicket()) + ",";
      body += "\"symbol\":\"" + OrderSymbol() + "\",";
      body += "\"side\":\"" + side + "\",";
      body += "\"lots\":" + DoubleToString(OrderLots(), 2) + ",";
      body += "\"open_price\":" + DoubleToString(OrderOpenPrice(), (int)MarketInfo(OrderSymbol(), MODE_DIGITS)) + ",";
      body += "\"profit\":" + DoubleToString(OrderProfit() + OrderSwap() + OrderCommission(), 2) + ",";
      body += "\"open_time\":" + IntegerToString((int)OrderOpenTime()) + ",";
      body += "\"strategy\":\"" + EscapeJson(strat) + "\",";
      body += "\"comment\":\"" + EscapeJson(OrderComment()) + "\"";
      body += "}";
   }
   body += "]}";

   FileWriteString(h, body);
   FileClose(h);
}

//+------------------------------------------------------------------+
void WriteStatus(const string state, const string msg, const string detail)
{
   string path = FILE_PREFIX + "status.json";
   int h = FileOpen(path, FILE_WRITE|FILE_TXT|FILE_COMMON|FILE_ANSI);
   if(h == INVALID_HANDLE) return;
   string body = "{";
   body += "\"ts\":\"" + TimeToStr(TimeCurrent(), TIME_DATE|TIME_SECONDS) + "\",";
   body += "\"state\":\"" + state + "\",";
   body += "\"message\":\"" + EscapeJson(msg) + "\",";
   body += "\"detail\":\"" + EscapeJson(detail) + "\",";
   body += "\"equity\":" + DoubleToString(AccountEquity(), 2) + ",";
   body += "\"heat_pct\":" + DoubleToString(CurrentHeatPct(), 4) + ",";
   body += "\"halted_daily\":" + (g_haltedDaily ? "true" : "false");
   body += "}";
   FileWriteString(h, body);
   FileClose(h);
}

//+------------------------------------------------------------------+
string EscapeJson(const string s)
{
   string o = s;
   StringReplace(o, "\\", "\\\\");
   StringReplace(o, "\"", "\\\"");
   StringReplace(o, "\n", " ");
   StringReplace(o, "\r", " ");
   return o;
}

//+------------------------------------------------------------------+
void LogDecision(const string eventType, const string strategy, const string symbol,
                 const double confidence, const string decision, const string reasons,
                 const string symbolsCsv, const double corr, const double zscore,
                 const double arbBps, const double heat, const string news)
{
   if(!InpLogDecisions) return;
   string path = FILE_PREFIX + "decisions.jsonl";
   int h = FileOpen(path, FILE_READ|FILE_WRITE|FILE_TXT|FILE_COMMON|FILE_ANSI);
   if(h == INVALID_HANDLE)
      h = FileOpen(path, FILE_WRITE|FILE_TXT|FILE_COMMON|FILE_ANSI);
   if(h == INVALID_HANDLE) return;
   FileSeek(h, 0, SEEK_END);

   string line = "{";
   line += "\"ts\":\"" + TimeToStr(TimeCurrent(), TIME_DATE|TIME_SECONDS) + "\",";
   line += "\"event\":\"" + eventType + "\",";
   line += "\"strategy\":\"" + EscapeJson(strategy) + "\",";
   line += "\"symbol\":\"" + EscapeJson(symbol) + "\",";
   line += "\"symbols\":\"" + EscapeJson(symbolsCsv) + "\",";
   line += "\"confidence\":" + DoubleToString(confidence, 4) + ",";
   line += "\"decision\":\"" + EscapeJson(decision) + "\",";
   line += "\"reasons\":\"" + EscapeJson(reasons) + "\",";
   line += "\"corr\":" + DoubleToString(corr, 4) + ",";
   line += "\"zscore\":" + DoubleToString(zscore, 4) + ",";
   line += "\"arb_bps\":" + DoubleToString(arbBps, 4) + ",";
   line += "\"news\":\"" + EscapeJson(news) + "\",";
   line += "\"risk\":{\"heat_pct\":" + DoubleToString(heat, 4) +
           ",\"equity\":" + DoubleToString(AccountEquity(), 2) +
           ",\"open_trades\":" + IntegerToString(CountTradesTotal()) + "}";
   line += "}";

   FileWriteString(h, line + "\n");
   FileClose(h);
}

//+------------------------------------------------------------------+
// Minimal JSON field extractors (flat / simple nested)
string JsonGetString(const string json, const string key)
{
   string pat = "\"" + key + "\"";
   int p = StringFind(json, pat);
   if(p < 0) return "";
   p = StringFind(json, ":", p);
   if(p < 0) return "";
   p++;
   while(p < StringLen(json) && StringGetCharacter(json, p) == ' ') p++;
   if(p >= StringLen(json)) return "";
   if(StringGetCharacter(json, p) == '"')
   {
      p++;
      int end = StringFind(json, "\"", p);
      if(end < 0) return "";
      return StringSubstr(json, p, end - p);
   }
   int end2 = p;
   while(end2 < StringLen(json))
   {
      int ch = StringGetCharacter(json, end2);
      if(ch == ',' || ch == '}' || ch == ']') break;
      end2++;
   }
   string num = StringSubstr(json, p, end2 - p);
   StringTrimLeft(num);
   StringTrimRight(num);
   return num;
}

double JsonGetDouble(const string json, const string key)
{
   return StrToDouble(JsonGetString(json, key));
}

//+------------------------------------------------------------------+
void ProcessBrainSignal()
{
   string path = FILE_PREFIX + "signal.json";
   if(!FileIsExist(path, FILE_COMMON)) return;

   int h = FileOpen(path, FILE_READ|FILE_TXT|FILE_COMMON|FILE_ANSI);
   if(h == INVALID_HANDLE) return;
   string json = "";
   while(!FileIsEnding(h))
      json += FileReadString(h);
   FileClose(h);
   if(StringLen(json) < 10) return;

   int seq = (int)JsonGetDouble(json, "seq");
   string action   = JsonGetString(json, "action"); // buy|sell|basket|close|skip|flatten
   string symbol   = JsonGetString(json, "symbol");
   string legs     = JsonGetString(json, "legs");
   string strategy = JsonGetString(json, "strategy");
   string reasons  = JsonGetString(json, "reasons");
   string news     = JsonGetString(json, "news");
   string symbols  = JsonGetString(json, "symbols");
   string sigTs    = JsonGetString(json, "ts");
   double conf     = JsonGetDouble(json, "confidence");
   double corr     = JsonGetDouble(json, "corr");
   double zscore   = JsonGetDouble(json, "zscore");
   double arbBps   = JsonGetDouble(json, "arb_bps");
   int    slPoints = (int)JsonGetDouble(json, "sl_points");
   int    tpPoints = (int)JsonGetDouble(json, "tp_points");
   double riskScale = JsonGetDouble(json, "risk_scale");
   double closePct  = JsonGetDouble(json, "close_pct");
   double modifySL  = JsonGetDouble(json, "modify_sl");
   // SL 0 → ใช้ default กันพอร์ต; TP 0 = ไม่ตั้ง TP (ออกตาม Brain edge/z)
   if(slPoints <= 0) slPoints = InpDefaultSLPoints;
   if(tpPoints < 0) tpPoints = InpDefaultTPPoints;
   if(strategy == "test_trade" && tpPoints <= 0) tpPoints = InpDefaultTPPoints;
   if(riskScale <= 0) riskScale = 1.0;

   // Accept new signal by fingerprint (seq may reset when Brain restarts)
   string fp = IntegerToString(seq) + "|" + sigTs + "|" + action + "|" + legs + "|" + reasons;
   if(fp == g_lastSignalFp) return;
   g_lastSignalFp = fp;
   if(seq > g_signalSeq) g_signalSeq = seq;

   string decision = action;
   string finalReasons = reasons;
   if(StringLen(legs) > 0)
      symbols = legs;

   // IPC ping from dashboard/API — proves localhost → EA path works
   if(strategy == "ipc_ping" || reasons == "ipc_ping")
   {
      LogDecision("ipc_ping", "ipc_ping", symbol, conf, "pong",
                  "EA received localhost signal seq=" + IntegerToString(seq),
                  symbols, 0, 0, 0, CurrentHeatPct(), news);
      WriteStatus("pong", "ipc_ping ok", IntegerToString(seq));
      Print("JokerMultiBrain: IPC PONG seq=", seq);
      return;
   }

   if(action == "" || action == "skip")
   {
      LogDecision("signal_eval", strategy, symbol, conf, "skip",
                  finalReasons, symbols, corr, zscore, arbBps, CurrentHeatPct(), news);
      WriteStatus("idle", "brain skip", reasons);
      return;
   }

   // Paper / shadow — log would-trade, never open
   if(action == "paper")
   {
      LogDecision("paper", strategy, symbol, conf, "paper",
                  finalReasons, symbols, corr, zscore, arbBps, CurrentHeatPct(), news);
      WriteStatus("paper", "shadow only", reasons);
      Print("JokerMultiBrain: PAPER shadow seq=", seq, " ", strategy, " ", legs);
      return;
   }

   // Exits / manage always allowed (even if AllowTrading=false)
   if(action == "flatten")
   {
      CloseAllMagic();
      LogDecision("trade", strategy, symbol, conf, "flatten",
                  finalReasons, symbols, corr, zscore, arbBps, CurrentHeatPct(), news);
      WriteStatus("flatten", "closed all", reasons);
      return;
   }

   if(action == "modify")
   {
      int ticket = (int)JsonGetDouble(json, "ticket");
      if(ticket > 0 && modifySL > 0)
         ModifyTicketSL(ticket, modifySL);
      else if(modifySL > 0 && StringLen(symbol) > 0)
         ModifySymbolSL(symbol, modifySL);
      LogDecision("trade", strategy, symbol, conf, "modify",
                  finalReasons, symbols, corr, zscore, arbBps, CurrentHeatPct(), news);
      WriteStatus("modified", symbol, reasons);
      return;
   }

   if(action == "close" || action == "partial")
   {
      int ticket = (int)JsonGetDouble(json, "ticket");
      if(ticket > 0)
      {
         if(closePct > 0.0 && closePct < 1.0)
            CloseTicketPartial(ticket, closePct);
         else
            CloseTicket(ticket);
      }
      else if(StringLen(legs) > 0)
         CloseLegs(legs);
      else
         CloseSymbol(symbol);
      LogDecision("trade", strategy, symbol, conf, action,
                  finalReasons, symbols, corr, zscore, arbBps, CurrentHeatPct(), news);
      WriteStatus("closed", ticket > 0 ? ("ticket " + IntegerToString(ticket)) : ("basket " + legs), reasons);
      return;
   }

   if(conf < EffMinConf())
   {
      decision = "skip";
      finalReasons = reasons + "; low_confidence";
      LogDecision("signal_eval", strategy, symbol, conf, decision,
                  finalReasons, symbols, corr, zscore, arbBps, CurrentHeatPct(), news);
      return;
   }

   if(!EffAllowTrading())
   {
      decision = "skip";
      finalReasons = reasons + "; trading_disabled";
      LogDecision("signal_eval", strategy, symbol, conf, decision,
                  finalReasons, symbols, corr, zscore, arbBps, CurrentHeatPct(), news);
      return;
   }

   bool isTest = (strategy == "test_trade");
   if(isTest && !EffAllowTest())
   {
      LogDecision("signal_eval", strategy, symbol, conf, "skip",
                  reasons + "; test_trade_disabled", symbols, corr, zscore, arbBps,
                  CurrentHeatPct(), news);
      WriteStatus("idle", "test_trade blocked", "");
      return;
   }

   // --- multi-leg basket (pairs / triangle) ---
   if(action == "basket")
   {
      if(!EffAllowBasket())
      {
         LogDecision("signal_eval", strategy, symbol, conf, "skip",
                     reasons + "; basket_disabled", symbols, corr, zscore, arbBps,
                     CurrentHeatPct(), news);
         return;
      }
      if(StringLen(legs) < 3)
      {
         LogDecision("signal_eval", strategy, symbol, conf, "skip",
                     reasons + "; empty_legs", symbols, corr, zscore, arbBps,
                     CurrentHeatPct(), news);
         return;
      }
      bool okBasket = OpenBasket(legs, slPoints, tpPoints, strategy, conf, reasons, riskScale);
      LogDecision("trade", strategy, symbol, conf, okBasket ? "basket" : "basket_error",
                  okBasket ? reasons : (reasons + "; basket_failed_err_" + IntegerToString(GetLastError())),
                  legs, corr, zscore, arbBps, CurrentHeatPct(), news);
      WriteStatus(okBasket ? "traded" : "error", "basket " + legs, reasons);
      return;
   }

   if(symbol == "" || (action != "buy" && action != "sell"))
   {
      LogDecision("signal_eval", strategy, symbol, conf, "skip",
                  "invalid_action_or_symbol; " + reasons, symbols, corr, zscore, arbBps,
                  CurrentHeatPct(), news);
      return;
   }

   if(!SpreadOk(symbol))
   {
      LogDecision("signal_eval", strategy, symbol, conf, "skip",
                  reasons + "; spread_too_wide", symbols, corr, zscore, arbBps,
                  CurrentHeatPct(), news);
      return;
   }

   if(CountTradesSymbol(symbol) >= InpMaxTradesSymbol)
   {
      LogDecision("signal_eval", strategy, symbol, conf, "skip",
                  reasons + "; max_trades_symbol", symbols, corr, zscore, arbBps,
                  CurrentHeatPct(), news);
      return;
   }

   if(!PortfolioAllowsNew())
   {
      LogDecision("signal_eval", strategy, symbol, conf, "skip",
                  reasons + "; portfolio_heat_or_max_trades", symbols, corr, zscore, arbBps,
                  CurrentHeatPct(), news);
      return;
   }

   // test_trade → minimum lot only (proves real OrderSend from localhost)
   double scale = isTest ? 0.0 : riskScale; // 0.0 => force min lot in OpenTradeTicket
   bool ok = OpenTrade(symbol, action, slPoints, tpPoints, strategy, conf, scale);
   int err = GetLastError();
   LogDecision("trade", strategy, symbol, conf, ok ? action : "error",
               ok ? (isTest ? "TEST_ORDER_OK min_lot; " : "") + reasons
                  : (reasons + "; OrderSend_failed_" + IntegerToString(err)),
               symbols, corr, zscore, arbBps, CurrentHeatPct(), news);
   WriteStatus(ok ? (isTest ? "test_traded" : "traded") : "error",
               action + " " + symbol, ok ? "ok" : IntegerToString(err));
   if(ok)
      Print("JokerMultiBrain: ORDER OK ", action, " ", symbol, " strategy=", strategy);
   else
      Print("JokerMultiBrain: ORDER FAIL ", action, " ", symbol, " err=", err);
}

//+------------------------------------------------------------------+
// legs format: "EURUSDm:sell,GBPUSDm:buy" or 3 legs for triangle
bool OpenBasket(const string legs, const int slPoints, const int tpPoints,
                const string strategy, const double conf, const string reasons,
                const double riskScale)
{
   string parts[];
   int n = StringSplit(legs, ',', parts);
   if(n <= 0) return false;

   // pre-check room + spreads
   if(CountTradesTotal() + n > InpMaxTradesTotal) return false;
   if(CurrentHeatPct() >= EffMaxHeat()) return false;

   for(int i = 0; i < n; i++)
   {
      string sym = "";
      string side = "";
      if(!ParseLeg(parts[i], sym, side)) return false;
      if(!SpreadOk(sym)) return false;
      if(CountTradesSymbol(sym) >= InpMaxTradesSymbol) return false;
   }

   // notional-balanced lots (USD-ish) with risk split across legs
   double lots[];
   ArrayResize(lots, n);
   if(!ComputeBalancedLots(parts, n, slPoints, lots)) return false;
   if(riskScale > 0.0 && riskScale < 1.0)
   {
      for(int ri = 0; ri < n; ri++)
      {
         string rsym = "";
         string rside = "";
         ParseLeg(parts[ri], rsym, rside);
         lots[ri] = NormalizeLot(rsym, lots[ri] * riskScale);
      }
   }

   int openedTickets[];
   ArrayResize(openedTickets, 0);

   for(int j = 0; j < n; j++)
   {
      string sym = "";
      string side = "";
      ParseLeg(parts[j], sym, side);
      int ticket = OpenTradeTicketLots(sym, side, lots[j], slPoints, tpPoints, strategy, conf);
      if(ticket <= 0)
      {
         if(InpBasketRollback)
         {
            for(int k = ArraySize(openedTickets) - 1; k >= 0; k--)
               CloseTicket(openedTickets[k]);
         }
         return false;
      }
      int sz = ArraySize(openedTickets);
      ArrayResize(openedTickets, sz + 1);
      openedTickets[sz] = ticket;
   }
   return true;
}

//+------------------------------------------------------------------+
bool ParseLeg(const string leg, string &sym, string &side)
{
   string s = leg;
   StringTrimLeft(s);
   StringTrimRight(s);
   int p = StringFind(s, ":");
   if(p <= 0) return false;
   sym = StringSubstr(s, 0, p);
   side = StringSubstr(s, p + 1);
   StringTrimLeft(sym);
   StringTrimRight(sym);
   StringTrimLeft(side);
   StringTrimRight(side);
   if(side == "BUY" || side == "Buy") side = "buy";
   if(side == "SELL" || side == "Sell") side = "sell";
   return (StringLen(sym) > 0 && (side == "buy" || side == "sell"));
}

//+------------------------------------------------------------------+
bool OpenTrade(const string sym, const string side, const int slPoints, const int tpPoints,
               const string strategy, const double conf, const double riskScale)
{
   return (OpenTradeTicket(sym, side, slPoints, tpPoints, strategy, conf, riskScale) > 0);
}

//+------------------------------------------------------------------+
int OpenTradeTicket(const string sym, const string side, const int slPoints, const int tpPoints,
                    const string strategy, const double conf, const double riskScale)
{
   double lot = CalcLot(sym, slPoints);
   if(riskScale <= 0.0 || strategy == "test_trade")
      lot = MarketInfo(sym, MODE_MINLOT); // forced minimum for IPC trade test
   else if(riskScale > 0 && riskScale < 1.0)
      lot = NormalizeLot(sym, lot * riskScale);
   lot = NormalizeLot(sym, lot);

   int type = (side == "buy") ? OP_BUY : OP_SELL;
   double price = (type == OP_BUY) ? MarketInfo(sym, MODE_ASK) : MarketInfo(sym, MODE_BID);
   double point = MarketInfo(sym, MODE_POINT);
   int digits = (int)MarketInfo(sym, MODE_DIGITS);

   double sl = 0, tp = 0;
   if(slPoints > 0 || tpPoints > 0)
   {
      if(type == OP_BUY)
      {
         if(slPoints > 0) sl = NormalizeDouble(price - slPoints * point, digits);
         if(tpPoints > 0) tp = NormalizeDouble(price + tpPoints * point, digits);
      }
      else
      {
         if(slPoints > 0) sl = NormalizeDouble(price + slPoints * point, digits);
         if(tpPoints > 0) tp = NormalizeDouble(price - tpPoints * point, digits);
      }
   }

   string comment = "JMB|" + strategy + "|" + DoubleToString(conf, 2);
   int ticket = OrderSend(sym, type, lot, price, InpSlippage, sl, tp, comment, InpMagic, 0,
                          (type == OP_BUY) ? clrDodgerBlue : clrOrangeRed);
   return ticket;
}

//+------------------------------------------------------------------+
double NormalizeLot(const string sym, const double lotsIn)
{
   double minLot  = MarketInfo(sym, MODE_MINLOT);
   double maxLot  = MarketInfo(sym, MODE_MAXLOT);
   double lotStep = MarketInfo(sym, MODE_LOTSTEP);
   double lots = lotsIn;
   if(lotStep > 0)
      lots = MathFloor(lots / lotStep) * lotStep;
   if(lots < minLot) lots = minLot;
   if(lots > maxLot) lots = maxLot;
   return NormalizeDouble(lots, 2);
}

//+------------------------------------------------------------------+
void CloseTicket(const int ticket)
{
   if(!OrderSelect(ticket, SELECT_BY_TICKET)) return;
   string sym = OrderSymbol();
   double price = (OrderType() == OP_BUY) ? MarketInfo(sym, MODE_BID) : MarketInfo(sym, MODE_ASK);
   OrderClose(ticket, OrderLots(), price, InpSlippage, clrGray);
}

//+------------------------------------------------------------------+
void CloseTicketPartial(const int ticket, const double pct)
{
   if(!OrderSelect(ticket, SELECT_BY_TICKET)) return;
   string sym = OrderSymbol();
   double lots = NormalizeLot(sym, OrderLots() * pct);
   double minLot = MarketInfo(sym, MODE_MINLOT);
   if(lots < minLot) lots = minLot;
   if(lots >= OrderLots())
   {
      CloseTicket(ticket);
      return;
   }
   double price = (OrderType() == OP_BUY) ? MarketInfo(sym, MODE_BID) : MarketInfo(sym, MODE_ASK);
   OrderClose(ticket, lots, price, InpSlippage, clrGray);
}

//+------------------------------------------------------------------+
void ModifyTicketSL(const int ticket, const double newSL)
{
   if(!OrderSelect(ticket, SELECT_BY_TICKET)) return;
   string sym = OrderSymbol();
   int digits = (int)MarketInfo(sym, MODE_DIGITS);
   double sl = NormalizeDouble(newSL, digits);
   double tp = OrderTakeProfit();
   // only tighten SL
   if(OrderType() == OP_BUY)
   {
      if(OrderStopLoss() > 0 && sl <= OrderStopLoss()) return;
      if(sl >= MarketInfo(sym, MODE_BID)) return;
   }
   else
   {
      if(OrderStopLoss() > 0 && sl >= OrderStopLoss()) return;
      if(sl <= MarketInfo(sym, MODE_ASK)) return;
   }
   OrderModify(ticket, OrderOpenPrice(), sl, tp, 0, clrYellow);
}

//+------------------------------------------------------------------+
void ModifySymbolSL(const string sym, const double newSL)
{
   for(int i = OrdersTotal() - 1; i >= 0; i--)
   {
      if(!OrderSelect(i, SELECT_BY_POS, MODE_TRADES)) continue;
      if(OrderMagicNumber() != InpMagic) continue;
      if(OrderSymbol() != sym) continue;
      ModifyTicketSL(OrderTicket(), newSL);
   }
}

//+------------------------------------------------------------------+
void CloseLegs(const string legs)
{
   string parts[];
   int n = StringSplit(legs, ',', parts);
   for(int i = 0; i < n; i++)
   {
      string sym = "";
      string side = "";
      if(ParseLeg(parts[i], sym, side))
         CloseSymbol(sym);
   }
}

//+------------------------------------------------------------------+
void CloseSymbol(const string sym)
{
   for(int i = OrdersTotal() - 1; i >= 0; i--)
   {
      if(!OrderSelect(i, SELECT_BY_POS, MODE_TRADES)) continue;
      if(OrderMagicNumber() != InpMagic) continue;
      if(OrderSymbol() != sym) continue;
      double price = (OrderType() == OP_BUY) ? MarketInfo(sym, MODE_BID) : MarketInfo(sym, MODE_ASK);
      OrderClose(OrderTicket(), OrderLots(), price, InpSlippage, clrGray);
   }
}

//+------------------------------------------------------------------+
void CloseAllMagic()
{
   for(int i = OrdersTotal() - 1; i >= 0; i--)
   {
      if(!OrderSelect(i, SELECT_BY_POS, MODE_TRADES)) continue;
      if(OrderMagicNumber() != InpMagic) continue;
      string sym = OrderSymbol();
      double price = (OrderType() == OP_BUY) ? MarketInfo(sym, MODE_BID) : MarketInfo(sym, MODE_ASK);
      OrderClose(OrderTicket(), OrderLots(), price, InpSlippage, clrGray);
   }
}

//+------------------------------------------------------------------+
string StrategyFromComment(const string cmt)
{
   // JMB|stat_arb|0.71 — never return raw "from #ticket" / "to #ticket"
   int p1 = StringFind(cmt, "|");
   if(p1 >= 0)
   {
      int p2 = StringFind(cmt, "|", p1 + 1);
      if(p2 < 0) return StringSubstr(cmt, p1 + 1);
      return StringSubstr(cmt, p1 + 1, p2 - p1 - 1);
   }
   return "";
}

string ResolveStrategyComment(const string cmt)
{
   string s = StrategyFromComment(cmt);
   if(s != "" && StringFind(s, "#") < 0) return s;

   int hash = StringFind(cmt, "#");
   if(hash < 0) return "unknown";
   int linked = (int)StringToInteger(StringSubstr(cmt, hash + 1));
   if(linked <= 0) return "unknown";

   int cur = OrderTicket();
   bool ok = OrderSelect(linked, SELECT_BY_TICKET, MODE_TRADES);
   if(!ok) ok = OrderSelect(linked, SELECT_BY_TICKET, MODE_HISTORY);
   string resolved = "unknown";
   if(ok)
   {
      resolved = StrategyFromComment(OrderComment());
      if(resolved == "" || StringFind(resolved, "#") >= 0) resolved = "unknown";
   }
   if(cur > 0) OrderSelect(cur, SELECT_BY_TICKET, MODE_TRADES);
   return resolved;
}

//+------------------------------------------------------------------+
double ApproxNotionalUSD(const string sym)
{
   double lotsize = MarketInfo(sym, MODE_LOTSIZE);
   double bid = MarketInfo(sym, MODE_BID);
   if(lotsize <= 0 || bid <= 0) return 100000;
   // rough FX notional in quote terms; JPY pairs get large numbers — normalize via tickvalue ratio
   double tv = MarketInfo(sym, MODE_TICKVALUE);
   double ts = MarketInfo(sym, MODE_TICKSIZE);
   if(tv > 0 && ts > 0 && bid > 0)
      return (lotsize * tv / ts) * ts; // contract value proxy in account currency
   return lotsize * bid;
}

//+------------------------------------------------------------------+
bool ComputeBalancedLots(string &parts[], const int n, const int slPoints, double &lots[])
{
   string sym0 = "";
   string side0 = "";
   if(!ParseLeg(parts[0], sym0, side0)) return false;
   double baseLot = CalcLot(sym0, slPoints) / MathMax(1, n);
   double baseN = ApproxNotionalUSD(sym0);
   if(baseN <= 0) baseN = 1;
   double targetNotional = baseLot * baseN;

   for(int i = 0; i < n; i++)
   {
      string sym = "";
      string side = "";
      ParseLeg(parts[i], sym, side);
      double ntl = ApproxNotionalUSD(sym);
      if(ntl <= 0) ntl = baseN;
      lots[i] = NormalizeLot(sym, targetNotional / ntl);
   }
   return true;
}

//+------------------------------------------------------------------+
int OpenTradeTicketLots(const string sym, const string side, const double lotsIn,
                        const int slPoints, const int tpPoints,
                        const string strategy, const double conf)
{
   double lot = NormalizeLot(sym, lotsIn);
   int type = (side == "buy") ? OP_BUY : OP_SELL;
   double price = (type == OP_BUY) ? MarketInfo(sym, MODE_ASK) : MarketInfo(sym, MODE_BID);
   double point = MarketInfo(sym, MODE_POINT);
   int digits = (int)MarketInfo(sym, MODE_DIGITS);
   double sl = 0, tp = 0;
   if(slPoints > 0 || tpPoints > 0)
   {
      if(type == OP_BUY)
      {
         if(slPoints > 0) sl = NormalizeDouble(price - slPoints * point, digits);
         if(tpPoints > 0) tp = NormalizeDouble(price + tpPoints * point, digits);
      }
      else
      {
         if(slPoints > 0) sl = NormalizeDouble(price + slPoints * point, digits);
         if(tpPoints > 0) tp = NormalizeDouble(price - tpPoints * point, digits);
      }
   }
   string comment = "JMB|" + strategy + "|" + DoubleToString(conf, 2);
   return OrderSend(sym, type, lot, price, InpSlippage, sl, tp, comment, InpMagic, 0,
                    (type == OP_BUY) ? clrDodgerBlue : clrOrangeRed);
}

//+------------------------------------------------------------------+
void WriteHistoryBars(const string reason)
{
   int bars = InpHistoryBars;
   if(bars < 30) bars = 30;
   if(bars > 500) bars = 500;

   // need bars+1 closes to compute `bars` returns
   string path = FILE_PREFIX + "history.json";
   int h = FileOpen(path, FILE_WRITE|FILE_TXT|FILE_COMMON|FILE_ANSI);
   if(h == INVALID_HANDLE)
   {
      Print("WriteHistoryBars: cannot open history.json");
      return;
   }

   string body = "{";
   body += "\"ts\":\"" + TimeToStr(TimeCurrent(), TIME_DATE|TIME_SECONDS) + "\",";
   body += "\"server_time\":" + IntegerToString((int)TimeCurrent()) + ",";
   body += "\"timeframe\":\"M5\",";
   body += "\"bars\":" + IntegerToString(bars) + ",";
   body += "\"reason\":\"" + EscapeJson(reason) + "\",";
   body += "\"series\":[";

   for(int i = 0; i < g_symbolCount; i++)
   {
      string sym = g_symbols[i];
      int available = iBars(sym, PERIOD_M5);
      int use = bars;
      if(available < use + 2) use = available - 2;
      if(use < 5)
      {
         if(i > 0) body += ",";
         body += "{\"symbol\":\"" + sym + "\",\"returns\":[],\"closes\":[],\"times\":[]}";
         continue;
      }

      // oldest → newest: shift from use down to 1 (skip forming bar 0)
      string rets = "";
      string closes = "";
      string times = "";
      int digits = (int)MarketInfo(sym, MODE_DIGITS);
      for(int sh = use; sh >= 1; sh--)
      {
         double cNow = iClose(sym, PERIOD_M5, sh);
         double cPrev = iClose(sym, PERIOD_M5, sh + 1);
         double ret = 0;
         if(cPrev > 0) ret = (cNow - cPrev) / cPrev;
         datetime t = iTime(sym, PERIOD_M5, sh);
         if(StringLen(rets) > 0) rets += ",";
         if(StringLen(closes) > 0) closes += ",";
         if(StringLen(times) > 0) times += ",";
         rets += DoubleToString(ret, 8);
         closes += DoubleToString(cNow, digits);
         times += IntegerToString((int)t);
      }

      if(i > 0) body += ",";
      body += "{";
      body += "\"symbol\":\"" + sym + "\",";
      body += "\"returns\":[" + rets + "],";
      body += "\"closes\":[" + closes + "],";
      body += "\"times\":[" + times + "]";
      body += "}";
   }
   body += "]}";
   FileWriteString(h, body);
   FileClose(h);
   g_lastHistoryDump = TimeCurrent();
   Print("JokerMultiBrain: history.json written bars≈", bars, " reason=", reason);
}

//+------------------------------------------------------------------+
void LoadWebSettings()
{
   string path = FILE_PREFIX + "settings.json";
   if(!FileIsExist(path, FILE_COMMON)) return;
   int h = FileOpen(path, FILE_READ|FILE_TXT|FILE_COMMON|FILE_ANSI);
   if(h == INVALID_HANDLE) return;
   string json = "";
   while(!FileIsEnding(h))
      json += FileReadString(h);
   FileClose(h);
   if(StringLen(json) < 8) return;

   double v;
   v = JsonGetDouble(json, "min_ml_confidence"); if(v > 0) g_webMinConf = v;
   v = JsonGetDouble(json, "ea_min_confidence"); if(v > 0) g_webMinConf = v;
   v = JsonGetDouble(json, "ea_max_spread_points"); if(v > 0) g_webMaxSpread = (int)v;
   v = JsonGetDouble(json, "ea_risk_percent"); if(v > 0) g_webRiskPct = v;
   v = JsonGetDouble(json, "ea_max_daily_loss_pct"); if(v > 0) g_webMaxDaily = v;
   v = JsonGetDouble(json, "ea_max_heat_pct"); if(v > 0) g_webMaxHeat = v;
   v = JsonGetDouble(json, "max_hold_minutes"); if(v > 0) g_webMaxHold = (int)v;

   string t;
   t = JsonGetString(json, "allow_trade");
   if(t == "true" || t == "1") g_webAllowTrading = 1;
   if(t == "false" || t == "0") g_webAllowTrading = 0;
   t = JsonGetString(json, "ea_allow_trading");
   if(t == "true" || t == "1") g_webAllowTrading = 1;
   if(t == "false" || t == "0") g_webAllowTrading = 0;
   t = JsonGetString(json, "ea_allow_basket");
   if(t == "true" || t == "1") g_webAllowBasket = 1;
   if(t == "false" || t == "0") g_webAllowBasket = 0;
   t = JsonGetString(json, "ea_allow_test_trade");
   if(t == "true" || t == "1") g_webAllowTest = 1;
   if(t == "false" || t == "0") g_webAllowTest = 0;
}

//+------------------------------------------------------------------+
void CheckLocalTimeStop()
{
   int maxHold = EffMaxHold();
   if(maxHold <= 0) return;
   datetime now = TimeCurrent();
   for(int i = OrdersTotal() - 1; i >= 0; i--)
   {
      if(!OrderSelect(i, SELECT_BY_POS, MODE_TRADES)) continue;
      if(OrderMagicNumber() != InpMagic) continue;
      int heldMin = (int)((now - OrderOpenTime()) / 60);
      if(heldMin >= maxHold)
      {
         string sym = OrderSymbol();
         double price = (OrderType() == OP_BUY) ? MarketInfo(sym, MODE_BID) : MarketInfo(sym, MODE_ASK);
         if(OrderClose(OrderTicket(), OrderLots(), price, InpSlippage, clrGray))
         {
            LogDecision("exit", "time_stop", sym, 1.0, "close",
                        "local_time_stop held_min=" + IntegerToString(heldMin),
                        sym, 0, 0, 0, CurrentHeatPct(), "");
            WriteStatus("time_stop", "closed " + sym, IntegerToString(heldMin));
         }
      }
   }
}

//+------------------------------------------------------------------+
string ClosedTradeJSONLine()
{
   string side = (OrderType() == OP_BUY) ? "buy" : "sell";
   string strat = ResolveStrategyComment(OrderComment());
   string line = "{";
   line += "\"ticket\":" + IntegerToString(OrderTicket()) + ",";
   line += "\"symbol\":\"" + OrderSymbol() + "\",";
   line += "\"side\":\"" + side + "\",";
   line += "\"lots\":" + DoubleToString(OrderLots(), 2) + ",";
   line += "\"open_price\":" + DoubleToString(OrderOpenPrice(), 5) + ",";
   line += "\"close_price\":" + DoubleToString(OrderClosePrice(), 5) + ",";
   line += "\"profit\":" + DoubleToString(OrderProfit() + OrderSwap() + OrderCommission(), 2) + ",";
   line += "\"open_time\":\"" + TimeToStr(OrderOpenTime(), TIME_DATE|TIME_SECONDS) + "\",";
   line += "\"close_time\":\"" + TimeToStr(OrderCloseTime(), TIME_DATE|TIME_SECONDS) + "\",";
   line += "\"comment\":\"" + EscapeJson(OrderComment()) + "\",";
   line += "\"strategy\":\"" + EscapeJson(strat) + "\",";
   line += "\"zscore\":0,\"corr\":0,\"arb_bps\":0";
   line += "}";
   return line;
}

//+------------------------------------------------------------------+
void ExportClosedTrades()
{
   int total = OrdersHistoryTotal();
   for(int i = total - 1; i >= 0; i--)
   {
      if(!OrderSelect(i, SELECT_BY_POS, MODE_HISTORY)) continue;
      if(OrderMagicNumber() != InpMagic) continue;
      int ticket = OrderTicket();
      if(ticket <= g_lastHistoryTicket) continue;
      if(OrderCloseTime() <= 0) continue;

      string line = ClosedTradeJSONLine();
      string path = FILE_PREFIX + "trade_results.jsonl";
      int h = FileOpen(path, FILE_READ|FILE_WRITE|FILE_TXT|FILE_COMMON|FILE_ANSI);
      if(h == INVALID_HANDLE)
         h = FileOpen(path, FILE_WRITE|FILE_TXT|FILE_COMMON|FILE_ANSI);
      if(h != INVALID_HANDLE)
      {
         FileSeek(h, 0, SEEK_END);
         FileWriteString(h, line + "\n");
         FileClose(h);
      }
      if(ticket > g_lastHistoryTicket) g_lastHistoryTicket = ticket;
   }
}

//+------------------------------------------------------------------+
// Brain writes sync_request.json → dump closed magic trades (last N days)
void ProcessHistorySyncRequest()
{
   string reqPath = FILE_PREFIX + "sync_request.json";
   if(!FileIsExist(reqPath, FILE_COMMON)) return;

   int days = 2;
   int rh = FileOpen(reqPath, FILE_READ|FILE_TXT|FILE_COMMON|FILE_ANSI);
   if(rh != INVALID_HANDLE)
   {
      string raw = "";
      while(!FileIsEnding(rh))
         raw += FileReadString(rh);
      FileClose(rh);
      int p = StringFind(raw, "\"days\"");
      if(p >= 0)
      {
         int colon = StringFind(raw, ":", p);
         if(colon > 0)
         {
            string num = "";
            for(int c = colon + 1; c < StringLen(raw); c++)
            {
               int ch = StringGetCharacter(raw, c);
               if(ch >= '0' && ch <= '9')
                  num = StringConcatenate(num, CharToStr(ch));
               else if(StringLen(num) > 0) break;
            }
            if(StringLen(num) > 0) days = (int)StringToInteger(num);
         }
      }
   }
   if(days < 1) days = 1;
   if(days > 30) days = 30;

   datetime cutoff = TimeCurrent() - days * 86400;
   string body = "";
   int count = 0;
   int total = OrdersHistoryTotal();
   for(int i = 0; i < total; i++)
   {
      if(!OrderSelect(i, SELECT_BY_POS, MODE_HISTORY)) continue;
      if(OrderMagicNumber() != InpMagic) continue;
      if(OrderCloseTime() <= 0) continue;
      if(OrderCloseTime() < cutoff) continue;
      if(count > 0) body += ",";
      body += ClosedTradeJSONLine();
      count++;
   }

   string out = "{";
   out += "\"ts\":\"" + TimeToStr(TimeCurrent(), TIME_DATE|TIME_SECONDS) + "\",";
   out += "\"days\":" + IntegerToString(days) + ",";
   out += "\"count\":" + IntegerToString(count) + ",";
   out += "\"trades\":[" + body + "]";
   out += "}";

   string syncPath = FILE_PREFIX + "trade_sync.json";
   int wh = FileOpen(syncPath, FILE_WRITE|FILE_TXT|FILE_COMMON|FILE_ANSI);
   if(wh != INVALID_HANDLE)
   {
      FileWriteString(wh, out);
      FileClose(wh);
      WriteStatus("sync", "history dump", IntegerToString(count) + " trades / " + IntegerToString(days) + "d");
   }
   FileDelete(reqPath, FILE_COMMON);
}
//+------------------------------------------------------------------+
