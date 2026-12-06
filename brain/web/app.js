async function getJSON(url) {
  const r = await fetch(url);
  const text = await r.text();
  if (!r.ok) throw new Error(url + " " + r.status);
  if (!text || !text.trim()) throw new Error(url + " empty body");
  try {
    return JSON.parse(text);
  } catch (e) {
    throw new Error(url + " bad json: " + e.message);
  }
}

async function softJSON(url, opts) {
  const timeoutMs = opts && opts.timeoutMs > 0 ? opts.timeoutMs : 12000;
  const ctrl = typeof AbortController !== "undefined" ? new AbortController() : null;
  const timer = ctrl ? setTimeout(() => ctrl.abort(), timeoutMs) : null;
  try {
    const r = await fetch(url, ctrl ? { signal: ctrl.signal } : undefined);
    const text = await r.text();
    let data = {};
    try {
      data = text && text.trim() ? JSON.parse(text) : {};
    } catch (e) {
      if (!r.ok) return { ok: false, error: url + " " + r.status };
      return { ok: false, error: url + " bad json: " + e.message };
    }
    if (!r.ok) {
      return {
        ok: false,
        error: data.error || data.message || url + " " + r.status,
        data,
      };
    }
    return { ok: true, data };
  } catch (e) {
    const msg = e && e.name === "AbortError" ? "timeout" : e.message || String(e);
    return { ok: false, error: url + " " + msg };
  } finally {
    if (timer) clearTimeout(timer);
  }
}

async function postJSON(url, body) {
  const r = await fetch(url, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(body),
  });
  const text = await r.text();
  let data = {};
  try {
    data = text ? JSON.parse(text) : {};
  } catch (e) {
    return { ok: false, error: "bad json: " + e.message };
  }
  if (!r.ok) return { ok: false, error: data.error || r.statusText, data };
  return { ok: true, data };
}

function fillSettingsForm(s) {
  const form = document.getElementById("settings-form");
  if (!form || !s) return;
  Object.entries(s).forEach(([k, v]) => {
    const el = form.elements.namedItem(k);
    if (!el) return;
    if (el.type === "checkbox") el.checked = !!v;
    else el.value = v;
  });
}

function readSettingsForm() {
  const form = document.getElementById("settings-form");
  const s = {};
  Array.from(form.elements).forEach((el) => {
    if (!el.name) return;
    if (el.type === "checkbox") s[el.name] = el.checked;
    else if (el.type === "number") s[el.name] = Number(el.value);
    else s[el.name] = el.value;
  });
  // จุดเดียว: conf + allow_trade ใช้ร่วม Brain และ EA
  s.ea_min_confidence = s.min_ml_confidence;
  s.ea_allow_trading = !!s.allow_trade;
  return s;
}

function labBucketTable(rows, title) {
  if (!rows || !rows.length) return "";
  const body = rows
    .map((x) => {
      const cls = Number(x.expect_bps) >= 0 ? "profit-pos" : "profit-neg";
      return `<tr><td>${escapeHtml(String(x.key ?? ""))}</td><td>${x.n ?? 0}</td>
        <td>${fmt((x.hit_rate || 0) * 100, 0)}%</td>
        <td class="${cls}">${fmt(x.expect_bps, 1)}</td></tr>`;
    })
    .join("");
  return `<div class="lab-anal-block"><div class="lab-anal-h">${escapeHtml(title)}</div>
    <table class="lab-anal-table"><thead><tr><th>กลุ่ม</th><th>N</th><th>Hit</th><th>Expect</th></tr></thead>
    <tbody>${body}</tbody></table></div>`;
}

function labTradeList(rows, title, good) {
  if (!rows || !rows.length) return "";
  const items = rows
    .map((t) => {
      const cls = Number(t.profit_bps) >= 0 ? "profit-pos" : "profit-neg";
      return `<div class="lab-anal-trade">
        <div><b class="${cls}">${fmt(t.profit_bps, 1)} bps</b> · ${escapeHtml(t.side || "")} · ${escapeHtml(t.symbol || "")}
          · ${escapeHtml(t.profile || "—")} · exit=${escapeHtml(t.exit_reason || "—")}</div>
        <div class="news-meta">${escapeHtml(t.condition || t.reason || "")}</div>
      </div>`;
    })
    .join("");
  return `<div class="lab-anal-block"><div class="lab-anal-h ${good ? "good" : "bad"}">${escapeHtml(title)}</div>${items}</div>`;
}

function pairsTradeList(rows, title, good) {
  if (!rows || !rows.length) return "";
  const items = rows
    .map((t) => {
      const cls = Number(t.profit_bps) >= 0 ? "profit-pos" : "profit-neg";
      const legs = t.legs || t.side || "";
      return `<div class="lab-anal-trade">
        <div><b class="${cls}">${fmt(t.profit_bps, 1)} bps</b> · ${escapeHtml(legs)}
          · ปิด=${escapeHtml(t.exit_reason || "—")} · hold ${fmt(t.hold_min, 0)}m</div>
        <div class="news-meta">z ${fmt(t.entry_z, 2)} → ${fmt(t.exit_z, 2)}</div>
      </div>`;
    })
    .join("");
  return `<div class="lab-anal-block"><div class="lab-anal-h ${good ? "good" : "bad"}">${escapeHtml(title)}</div>${items}</div>`;
}

async function openPairsLabDetailPopup(key) {
  Swal.fire({
    ...swalDark,
    title: "วิเคราะห์คู่…",
    didOpen: () => Swal.showLoading(),
    allowOutsideClick: false,
  });
  const r = await softJSON("/api/pairs-lab/detail?key=" + encodeURIComponent(key));
  if (!r.ok) {
    await Swal.fire({ ...swalDark, icon: "error", title: "โหลดไม่สำเร็จ", text: r.error });
    return;
  }
  const d = r.data || {};
  const sum = d.summary || {};
  const verdicts = (d.verdicts || d.insights || []).map((x) => `<li>${escapeHtml(x)}</li>`).join("");
  const actions = [];
  if (d.status === "live") {
    actions.push(`<button type="button" class="btn btn-sm btn-warn" id="pairs-act-demote">Demote</button>`);
  } else if (d.status === "candidate") {
    actions.push(`<button type="button" class="btn btn-sm" id="pairs-act-promote">→ live</button>`);
    actions.push(`<button type="button" class="btn btn-sm btn-warn" id="pairs-act-demote">Demote → lab</button>`);
  } else if (d.promotable) {
    actions.push(`<button type="button" class="btn btn-sm" id="pairs-act-promote">→ candidate</button>`);
  } else {
    actions.push(`<button type="button" class="btn btn-sm btn-warn" id="pairs-act-promote" data-force="1">force live?</button>`);
  }
  const legsTable = (d.by_legs || [])
    .map((x) => {
      const cls = Number(x.expect_bps) >= 0 ? "profit-pos" : "profit-neg";
      const hi = d.preferred_leg && x.side === d.preferred_leg ? " · <b>แนะนำ</b>" : "";
      return `<tr><td>${escapeHtml(x.key || "")}${hi}<div class="news-meta">${escapeHtml(x.when_th || "")}</div></td>
        <td>${x.n ?? 0}</td><td>${fmt((x.hit_rate || 0) * 100, 0)}%</td>
        <td class="${cls}">${fmt(x.expect_bps, 1)}</td></tr>`;
    })
    .join("");
  const html = `
    <div class="lab-anal">
      <div class="lab-anal-sum">
        <b>${escapeHtml(d.status || "lab")}</b>
        · paper N=${sum.closed ?? 0} · hit ${fmt((sum.hit_rate || 0) * 100, 0)}%
        · exp <span class="${Number(sum.expect_bps) >= 0 ? "profit-pos" : "profit-neg"}">${fmt(sum.expect_bps, 1)}</span> bps
        · corr ${fmt(sum.live_corr, 2)} · z <span class="${Number(sum.live_z) >= 0 ? "profit-pos" : "profit-neg"}">${fmt(sum.live_z, 2)}</span>
        ${sum.paper_open ? ` · paper เปิด ${sum.paper_open}` : ""}
      </div>
      <div class="lab-anal-actions">${actions.join(" ")}</div>
      ${verdicts ? `<ul class="lab-anal-insights">${verdicts}</ul>` : ""}
      <div class="lab-anal-block">
        <div class="lab-anal-h">เปรียบขา (sell/buy vs buy/sell)</div>
        <table class="lab-anal-table"><thead><tr><th>ขา</th><th>N</th><th>Hit</th><th>Expect</th></tr></thead>
        <tbody>${legsTable || `<tr><td colspan="4" class="dec-empty">ยังไม่มีข้อมูล</td></tr>`}</tbody></table>
      </div>
      <div class="lab-anal-grid">
        ${pairsTradeList(d.best_trades, "ตะกร้าที่ดีสุด", true)}
        ${pairsTradeList(d.worst_trades, "ตะกร้าที่แย่สุด", false)}
      </div>
      <div class="lab-anal-grid">
        ${labBucketTable(d.by_session, "เซสชัน")}
        ${labBucketTable(d.by_exit, "เหตุปิด")}
      </div>
      <p class="hint" style="margin-top:8px">${escapeHtml(d.note_th || "")}</p>
    </div>`;
  await Swal.fire({
    ...swalDark,
    title: escapeHtml(d.label || key),
    width: Math.min(920, window.innerWidth - 24),
    html,
    confirmButtonText: "ปิด",
    didOpen: () => {
      const root = Swal.getHtmlContainer();
      if (!root) return;
      root.querySelector("#pairs-act-promote")?.addEventListener("click", async () => {
        const force = root.querySelector("#pairs-act-promote")?.getAttribute("data-force") === "1";
        Swal.close();
        const qs = "key=" + encodeURIComponent(key) + (force ? "&force=1" : "");
        const pr = await softJSON("/api/pairs-lab/promote?" + qs);
        if (!pr.ok) await Swal.fire({ ...swalDark, icon: "error", title: "Promote failed", text: pr.error });
        else refresh();
      });
      root.querySelector("#pairs-act-demote")?.addEventListener("click", async () => {
        Swal.close();
        const pr = await softJSON("/api/pairs-lab/demote?key=" + encodeURIComponent(key));
        if (!pr.ok) await Swal.fire({ ...swalDark, icon: "error", title: "Demote failed", text: pr.error });
        else refresh();
      });
    },
    customClass: { ...(swalDark.customClass || {}), popup: "joker-swal joker-swal-lab" },
  });
}

async function openLabDetailPopup(indicator) {
  Swal.fire({
    ...swalDark,
    title: "วิเคราะห์…",
    didOpen: () => Swal.showLoading(),
    allowOutsideClick: false,
  });
  const r = await softJSON("/api/lab/detail?indicator=" + encodeURIComponent(indicator));
  if (!r.ok) {
    await Swal.fire({ ...swalDark, icon: "error", title: "โหลดไม่สำเร็จ", text: r.error });
    return;
  }
  const d = r.data || {};
  const sum = d.summary || {};
  const insights = (d.insights || []).map((x) => `<li>${escapeHtml(x)}</li>`).join("");
  const prof = (d.profiles || [])
    .map((p) => {
      const cls = Number(p.expect_bps) >= 0 ? "profit-pos" : "profit-neg";
      return `<tr><td>${escapeHtml(p.profile || "")}</td><td>${p.n ?? 0}</td>
        <td>${fmt((p.hit_rate || 0) * 100, 0)}%</td>
        <td class="${cls}">${fmt(p.expect_bps, 1)}</td>
        <td>${fmt(p.avg_tp_bps, 0)}/${fmt(p.avg_sl_bps, 0)}</td></tr>`;
    })
    .join("");
  const live = d.live_exit?.ok || d.live_exit?.tp_bps
    ? `Live freeze: ${escapeHtml(d.live_exit.profile || "")} TP/SL ${fmt(d.live_exit.tp_bps, 1)}/${fmt(d.live_exit.sl_bps, 1)} bps`
    : "";
  const actions = [];
  if (d.status === "live") {
    actions.push(`<button type="button" class="btn btn-sm" id="lab-act-update">Update TP/SL from Lab</button>`);
    actions.push(`<button type="button" class="btn btn-sm btn-warn" id="lab-act-demote">Demote</button>`);
  } else if (d.status === "candidate") {
    if (d.promote_blocked || (sum.demote_cool_left_h > 0)) {
      actions.push(`<button type="button" class="btn btn-sm btn-warn" id="lab-act-promote">Force → live?</button>`);
    } else {
      actions.push(`<button type="button" class="btn btn-sm" id="lab-act-promote">→ live</button>`);
    }
    actions.push(`<button type="button" class="btn btn-sm btn-warn" id="lab-act-demote">Demote → lab</button>`);
  } else {
    actions.push(`<button type="button" class="btn btn-sm" id="lab-act-promote">Promote</button>`);
  }
  const html = `
    <div class="lab-anal">
      <div class="lab-anal-sum">
        status=<b>${escapeHtml(d.status || "lab")}</b>
        · policy N=${sum.policy_n ?? "—"} hit=${fmt((sum.hit_rate || 0) * 100, 1)}%
        · policy exp=<span class="${Number(sum.expect_bps) >= 0 ? "profit-pos" : "profit-neg"}">${fmt(sum.expect_bps, 1)}</span>
        · dual N=${sum.closed ?? 0} exp=${fmt(sum.dual_expect_bps, 1)}
        ${d.updatable ? ` · <span class="profit-pos">Lab ดีขึ้น — อัปเดตได้</span>` : ""}
        ${d.demote_suggested && d.status === "live" ? ` · <span class="profit-neg">ผลอ่อน — พิจารณา Demote</span>` : ""}
      </div>
      ${live ? `<div class="hint" style="margin:6px 0">${live}</div>` : ""}
      <div class="lab-anal-actions">${actions.join(" ")}</div>
      ${insights ? `<ul class="lab-anal-insights">${insights}</ul>` : ""}
      <div class="lab-anal-grid">
        ${labTradeList(d.best_trades, "ไม้ที่ดีสุด", true)}
        ${labTradeList(d.worst_trades, "ไม้ที่แย่สุด", false)}
      </div>
      <div class="lab-anal-grid">
        ${labBucketTable(d.by_side, "แยกตามฝั่ง")}
        ${labBucketTable(d.by_session, "แยกตามเซสชัน")}
        ${labBucketTable(d.by_exit, "แยกตามเหตุปิด")}
        ${labBucketTable(d.by_symbol, "สัญลักษณ์ (top)")}
      </div>
      ${
        prof
          ? `<div class="lab-anal-block"><div class="lab-anal-h">โปรไฟล์ TP/SL</div>
        <table class="lab-anal-table"><thead><tr><th>Profile</th><th>N</th><th>Hit</th><th>Expect</th><th>TP/SL</th></tr></thead>
        <tbody>${prof}</tbody></table></div>`
          : ""
      }
    </div>`;
  const popup = await Swal.fire({
    ...swalDark,
    title: escapeHtml(d.label_th || d.indicator || indicator),
    width: Math.min(920, window.innerWidth - 24),
    html,
    confirmButtonText: "ปิด",
    didOpen: () => {
      const root = Swal.getHtmlContainer();
      if (!root) return;
      root.querySelector("#lab-act-update")?.addEventListener("click", async () => {
        Swal.close();
        await labUpdateExit(indicator);
      });
      root.querySelector("#lab-act-demote")?.addEventListener("click", async () => {
        Swal.close();
        await labDemote(indicator);
      });
      root.querySelector("#lab-act-promote")?.addEventListener("click", async () => {
        Swal.close();
        await labPromote(indicator);
      });
    },
    customClass: { ...(swalDark.customClass || {}), popup: "joker-swal joker-swal-lab" },
  });
  void popup;
}

async function labPromote(ind, force) {
  Swal.fire({ ...swalDark, title: "Promoting…", didOpen: () => Swal.showLoading(), allowOutsideClick: false });
  const qs = "indicator=" + encodeURIComponent(ind) + (force ? "&force=1" : "");
  const r = await softJSON("/api/lab/promote?" + qs);
  if (!r.ok) {
    const needForce =
      r.data?.need_force === true ||
      /demote|force=1|คูลดาวน์|cooldown/i.test(String(r.error || ""));
    if (needForce && !force) {
      const ask = await Swal.fire({
        ...swalDark,
        icon: "warning",
        title: "ติด demote cooldown",
        html: escapeHtml(r.error || "") + "<br><br>บังคับขึ้น live เลยไหม?",
        showCancelButton: true,
        confirmButtonText: "Force → live",
        cancelButtonText: "ยกเลิก",
      });
      if (ask.isConfirmed) return labPromote(ind, true);
      return;
    }
    await Swal.fire({ ...swalDark, icon: "error", title: "Promote failed", text: r.error });
    return;
  }
  const lex = r.data.live_exit || {};
  const exitTxt = lex.tp_bps
    ? `<br>freeze TP/SL ${escapeHtml(lex.profile || "")} ${fmt(lex.tp_bps, 1)}/${fmt(lex.sl_bps, 1)} bps`
    : "";
  await Swal.fire({
    ...swalDark,
    icon: "success",
    title: `${r.data.indicator} → ${r.data.status}`,
    html: (r.data.note ? escapeHtml(r.data.note) : "") + exitTxt,
  });
  refresh();
}

async function labDemote(ind) {
  const ask = await Swal.fire({
    ...swalDark,
    icon: "warning",
    title: "ถอด promote?",
    text: ind + " จะหยุดส่งไม้จริง (Lab ยังจำลองต่อ)",
    showCancelButton: true,
    confirmButtonText: "Demote",
    cancelButtonText: "ยกเลิก",
    focusCancel: true,
  });
  if (!ask.isConfirmed) return;
  Swal.fire({ ...swalDark, title: "Demoting…", didOpen: () => Swal.showLoading(), allowOutsideClick: false });
  const r = await softJSON("/api/lab/demote?indicator=" + encodeURIComponent(ind));
  if (!r.ok) {
    await Swal.fire({ ...swalDark, icon: "error", title: "Demote failed", text: r.error });
    return;
  }
  await Swal.fire({
    ...swalDark,
    icon: "success",
    title: `${r.data.indicator} → ${r.data.status}`,
    text: r.data.note || "",
  });
  refresh();
}

async function pollJobUntilDone(statusUrl, title) {
  const popup = Swal.fire({
    ...swalDark,
    title: title || "Working…",
    html: `<div class="job-prog"><div class="job-prog-bar"><span id="job-prog-fill" style="width:0%"></span></div>
      <div id="job-prog-txt" class="hint">starting…</div></div>`,
    allowOutsideClick: false,
    showConfirmButton: false,
    didOpen: () => {},
  });
  const fill = () => document.getElementById("job-prog-fill");
  const txt = () => document.getElementById("job-prog-txt");
  let last = null;
  for (let i = 0; i < 600; i++) {
    await new Promise((r) => setTimeout(r, 400));
    const st = await softJSON(statusUrl);
    if (!st.ok) continue;
    const d = st.data || {};
    last = d;
    const pct = Math.max(0, Math.min(100, Number(d.pct) || 0));
    const el = fill();
    if (el) el.style.width = pct.toFixed(1) + "%";
    const cur = (d.current || []).join(", ");
    const line = `${pct.toFixed(0)}% · ${d.phase || ""} · done ${d.done ?? 0}/${d.total ?? "?"} · bars ${d.bars_done ?? 0}/${d.bars_total ?? "?"} · closed ${d.closed ?? 0}${cur ? " · " + cur : ""}`;
    const t = txt();
    if (t) t.textContent = line;
    if (!d.running && (d.finished_at || d.phase === "done" || d.phase === "error" || d.result)) {
      Swal.close();
      await popup;
      return d;
    }
  }
  Swal.close();
  return last;
}

document.getElementById("btn-lab-backfill")?.addEventListener("click", async () => {
  const ask = await Swal.fire({
    ...swalDark,
    icon: "question",
    title: "Backfill Indicator Lab?",
    text: "ย้อน M5 ขนานจาก history.json (force) — ดู progress ระหว่างรัน",
    showCancelButton: true,
    confirmButtonText: "Backfill",
    cancelButtonText: "ยกเลิก",
  });
  if (!ask.isConfirmed) return;
  const start = await softJSON("/api/lab/backfill?force=1");
  if (!start.ok) {
    await Swal.fire({ ...swalDark, icon: "error", title: "Backfill failed", text: start.error });
    return;
  }
  if (start.data?.skipped) {
    await Swal.fire({ ...swalDark, icon: "info", title: "ข้าม / รอ history", text: start.data.reason || "" });
    return;
  }
  const d = await pollJobUntilDone("/api/lab/backfill", "Lab backfill (parallel)");
  const res = d?.result || d || {};
  await Swal.fire({
    ...swalDark,
    icon: d?.error ? "error" : "success",
    title: d?.error ? "Backfill error" : `ปิด ${res.closed ?? d?.closed ?? 0} ไม้`,
    text: res.note_th || d?.message || d?.error || "",
  });
  refresh();
});

document.getElementById("btn-pairs-backfill")?.addEventListener("click", async () => {
  const ask = await Swal.fire({
    ...swalDark,
    icon: "question",
    title: "Backfill Pairs Lab?",
    text: "ย้อน history ขนานต่อคู่ (paper baskets) — เรียน mr_arb เหมือน Indicator Lab",
    showCancelButton: true,
    confirmButtonText: "Backfill",
    cancelButtonText: "ยกเลิก",
  });
  if (!ask.isConfirmed) return;
  const start = await softJSON("/api/pairs-lab/backfill?force=1");
  if (!start.ok) {
    await Swal.fire({ ...swalDark, icon: "error", title: "Backfill failed", text: start.error || start.data?.reason });
    return;
  }
  if (start.data?.skipped) {
    await Swal.fire({ ...swalDark, icon: "info", title: "ข้าม / รอ history", text: start.data.reason || "" });
    return;
  }
  const d = await pollJobUntilDone("/api/pairs-lab/backfill", "Pairs Lab backfill (parallel)");
  const res = d?.result || d || {};
  await Swal.fire({
    ...swalDark,
    icon: d?.error ? "error" : "success",
    title: d?.error ? "Backfill error" : `ปิด ${res.closed ?? d?.closed ?? 0} ตะกร้า`,
    text: res.note_th || d?.message || d?.error || "",
  });
  refresh();
});

async function labUpdateExit(ind) {
  Swal.fire({ ...swalDark, title: "Updating TP/SL…", didOpen: () => Swal.showLoading(), allowOutsideClick: false });
  const r = await softJSON("/api/lab/update-exit?indicator=" + encodeURIComponent(ind));
  if (!r.ok) {
    await Swal.fire({ ...swalDark, icon: "error", title: "Update failed", text: r.error });
    return;
  }
  const lex = r.data.live_exit || {};
  await Swal.fire({
    ...swalDark,
    icon: r.data.updated ? "success" : "info",
    title: r.data.updated ? "อัปเดต TP/SL แล้ว" : "ยังไม่ดีกว่าของเดิม",
    html: escapeHtml(r.data.note || "") +
      (lex.tp_bps ? `<br>now ${escapeHtml(lex.profile || "")} ${fmt(lex.tp_bps, 1)}/${fmt(lex.sl_bps, 1)} bps` : ""),
  });
  refresh();
}

let labQueueTimer = null;
let labQueueIdx = 0;
let consoleFinger = "";
let consolePinnedBottom = true;

function renderConsole(lines) {
  const el = document.getElementById("lab-console");
  if (!el) return;
  const arr = Array.isArray(lines) ? lines : [];
  const finger = arr.map((l) => (l.ts || "") + (l.msg || "")).join("|");
  if (finger === consoleFinger) return;
  consoleFinger = finger;
  const nearBottom = el.scrollHeight - el.scrollTop - el.clientHeight < 40;
  if (!arr.length) {
    el.innerHTML = `<div class="c-empty">รอ log จาก brain…</div>`;
    return;
  }
  el.innerHTML = arr
    .map((l) => {
      const lvl = escapeHtml(l.level || "info");
      return `<div class="c-line ${lvl}"><span class="c-ts">${escapeHtml(l.ts || "")}</span><span class="c-src">[${escapeHtml(l.src || "—")}]</span><span class="c-msg">${escapeHtml(l.msg || "")}</span></div>`;
    })
    .join("");
  if (consolePinnedBottom || nearBottom) {
    el.scrollTop = el.scrollHeight;
  }
}

document.getElementById("lab-console")?.addEventListener("scroll", () => {
  const el = document.getElementById("lab-console");
  if (!el) return;
  consolePinnedBottom = el.scrollHeight - el.scrollTop - el.clientHeight < 48;
});

document.getElementById("btn-console-clear")?.addEventListener("click", () => {
  consoleFinger = "";
  const el = document.getElementById("lab-console");
  if (el) el.innerHTML = `<div class="c-empty">cleared · รอ log ใหม่…</div>`;
});

/** Sequential chase across Status lights (queue / marquee) — Indicator + Pairs. */
function kickLabQueueChase() {
  if (labQueueTimer) return;
  labQueueTimer = setInterval(() => {
    const lights = [
      ...document.querySelectorAll("#lab-ind-body .row-light.queueable"),
      ...document.querySelectorAll("#pairs-lab-body .row-light.queueable"),
    ];
    if (!lights.length) {
      labQueueIdx = 0;
      return;
    }
    lights.forEach((el) => el.classList.remove("queue-on"));
    if (labQueueIdx >= lights.length) labQueueIdx = 0;
    lights[labQueueIdx].classList.add("queue-on");
    labQueueIdx += 1;
  }, 260);
}

let activeLabSub = "indicator";

function switchLabSub(sub) {
  if (!sub) sub = "indicator";
  if (sub === "shadow" || sub === "ind") sub = "indicator";
  activeLabSub = sub;
  document.querySelectorAll("#lab-subtabs .subtab").forEach((btn) => {
    const on = btn.dataset.labSub === sub;
    btn.classList.toggle("active", on);
    btn.setAttribute("aria-selected", on ? "true" : "false");
  });
  document.querySelectorAll("#tab-lab .lab-sub").forEach((pane) => {
    const on = pane.dataset.labSub === sub;
    pane.classList.toggle("active", on);
    if (on) pane.removeAttribute("hidden");
    else pane.setAttribute("hidden", "");
  });
  const hash = sub === "indicator" ? "lab" : "lab-" + sub;
  try {
    history.replaceState(null, "", "#" + hash);
  } catch (_) {}
}

document.getElementById("lab-subtabs")?.addEventListener("click", (ev) => {
  const btn = ev.target.closest(".subtab");
  if (!btn) return;
  switchLabSub(btn.dataset.labSub);
});

function renderPairsLab(data) {
  const note = document.getElementById("pairs-lab-note");
  const hint = document.getElementById("pairs-lab-hint");
  const body = document.getElementById("pairs-lab-body");
  const bases = data?.bases || [];
  const gates = data?.promote_gates || {};
  const gExp = document.getElementById("pairs-gate-exp");
  const gN = document.getElementById("pairs-gate-n");
  const gHit = document.getElementById("pairs-gate-hit");
  const minExp = gates.min_expect_bps ?? data?.min_avg_profit ?? 0;
  const minN = gates.min_n ?? data?.min_n ?? 8;
  const minHit = gates.min_hit ?? 0.5;
  if (gExp) gExp.textContent = `Paper Exp > ${fmt(minExp, 2)} bps`;
  if (gN) gN.textContent = `N ≥ ${minN}`;
  if (gHit) gHit.textContent = `Hit ≥ ${fmt(minHit * 100, 0)}%`;
  if (hint) {
    hint.textContent = `bases ${bases.length || 0} · catalog ${data?.catalog_n ?? 0} · filter=${data?.filter ? "on" : "off"} · live ${data?.live_n ?? 0}/${data?.top_k ?? 3} · cand ${data?.candidate_n ?? 0} · paper open ${data?.paper_open ?? 0}${data?.backfill_running ? " · backfill…" : ""} · คลิกแถวเพื่อวิเคราะห์`;
  }
  if (note) note.textContent = data?.note_th || "—";
  if (body) {
    body.innerHTML = "";
    const rows = data?.pairs || [];
    if (!rows.length) {
      body.innerHTML = `<tr><td colspan="9" class="dec-empty">ยังไม่มีคู่ในแคตตาล็อก</td></tr>`;
    } else {
      rows.forEach((r) => {
        const tr = document.createElement("tr");
        const st = r.status || "lab";
        const rowLight = r.row_light || (st === "live" ? "live" : st === "candidate" ? "candidate" : "lab");
        const rowTH = r.row_light_th || r.note_th || st;
        const queueable =
          rowLight === "active" || rowLight === "lab" || rowLight === "ready" ? " queueable" : "";
        const acts = [];
        if (st === "live") {
          acts.push(`<button type="button" class="btn btn-sm btn-warn btn-pairs-demote" data-key="${escapeHtml(r.key)}">Demote</button>`);
        } else if (st === "candidate") {
          acts.push(`<button type="button" class="btn btn-sm btn-pairs-promote" data-key="${escapeHtml(r.key)}">→ live</button>`);
        } else if (r.promotable) {
          acts.push(`<button type="button" class="btn btn-sm btn-pairs-promote" data-key="${escapeHtml(r.key)}">→ candidate</button>`);
        } else {
          acts.push(`<button type="button" class="btn btn-sm btn-warn btn-pairs-promote" data-key="${escapeHtml(r.key)}" data-force="1" title="force live">force?</button>`);
        }
        const realTxt = r.real_n ? `${fmt(r.avg_profit, 2)} (n=${r.real_n})` : "—";
        tr.className = "lab-row-click";
        tr.title = "คลิกเพื่อวิเคราะห์คู่นี้";
        tr.dataset.key = r.key || "";
        tr.innerHTML = `<td>${escapeHtml(r.label || r.key)}<div class="news-meta">${escapeHtml(r.note_th || "")}</div></td>
          <td class="lab-status-cell" title="${escapeHtml(rowTH)}">
            <span class="row-light ${escapeHtml(rowLight)}${queueable}"></span>
            <span class="lab-status-text">
              <b>${escapeHtml(st)}</b>
              <small>${escapeHtml(rowTH)}</small>
            </span>
          </td>
          <td>${r.n ?? 0}</td>
          <td>${fmt((r.hit_rate || 0) * 100, 0)}%</td>
          <td class="${Number(r.expect_bps) >= 0 ? "profit-pos" : "profit-neg"}">${fmt(r.expect_bps, 1)}</td>
          <td class="${Number(r.avg_profit) >= 0 ? "profit-pos" : "profit-neg"}">${realTxt}</td>
          <td class="${Number(r.live_corr) >= 0 ? "profit-pos" : "profit-neg"}">${fmt(r.live_corr, 2)}</td>
          <td class="${Number(r.live_z) >= 0 ? "profit-pos" : "profit-neg"}">${fmt(r.live_z, 2)}</td>
          <td class="lab-acts">${acts.join(" ")}</td>`;
        tr.addEventListener("click", (ev) => {
          if (ev.target.closest(".btn-pairs-promote, .btn-pairs-demote")) return;
          const k = tr.dataset.key;
          if (k) openPairsLabDetailPopup(k);
        });
        body.appendChild(tr);
      });
      body.querySelectorAll(".btn-pairs-promote").forEach((btn) => {
        btn.addEventListener("click", async (ev) => {
          ev.stopPropagation();
          const force = btn.getAttribute("data-force") === "1";
          const qs = "key=" + encodeURIComponent(btn.getAttribute("data-key") || "") + (force ? "&force=1" : "");
          const r = await softJSON("/api/pairs-lab/promote?" + qs);
          if (!r.ok) alert(r.error || "promote failed");
          else refresh();
        });
      });
      body.querySelectorAll(".btn-pairs-demote").forEach((btn) => {
        btn.addEventListener("click", async (ev) => {
          ev.stopPropagation();
          const r = await softJSON("/api/pairs-lab/demote?key=" + encodeURIComponent(btn.getAttribute("data-key") || ""));
          if (!r.ok) alert(r.error || "demote failed");
          else refresh();
        });
      });
      kickLabQueueChase();
    }
  }

  const plan = data?.train_plan || {};
  setText("pairs-train-summary", plan.summary_th || "—");
  const layers = document.getElementById("pairs-train-layers");
  if (layers) {
    layers.innerHTML = (plan.layers || [])
      .map((L) => {
        const badge = L.retrain ? `<span class="pill warn">retrain</span>` : `<span class="pill ok">online</span>`;
        return `<div class="pairs-train-card">
          <strong>${escapeHtml(L.title_th || L.id || "")} ${badge}</strong>
          <div>${escapeHtml(L.do || "")}</div>
          <div class="news-meta">${escapeHtml(L.freq_th || "")}</div>
        </div>`;
      })
      .join("");
  }
  const doEl = document.getElementById("pairs-train-do");
  if (doEl) {
    doEl.innerHTML = (plan.do_th || []).map((t) => `<li>${escapeHtml(t)}</li>`).join("");
  }
  const dontEl = document.getElementById("pairs-train-dont");
  if (dontEl) {
    dontEl.innerHTML = (plan.dont_th || []).map((t) => `<li>${escapeHtml(t)}</li>`).join("");
  }
}

function renderLab(data) {
  const note = document.getElementById("lab-note");
  const openHint = document.getElementById("lab-open-hint");
  const indBody = document.getElementById("lab-ind-body");
  const recentBody = document.getElementById("lab-recent-body");
  const gates = data?.promote_gates || {};
  const rules = data?.rules || {};
  const gExp = document.getElementById("lab-gate-exp");
  const gN = document.getElementById("lab-gate-n");
  const gHit = document.getElementById("lab-gate-hit");
  const netFloor = gates.net_floor_bps ?? rules.promote_net_floor_bps ?? rules.promote_expect_bps ?? 0;
  const minN = gates.min_n ?? rules.promote_min_n ?? 80;
  const minHit = gates.min_hit ?? rules.promote_hit ?? 0.52;
  if (gExp) gExp.textContent = `Policy Exp > ${fmt(netFloor, 2)} bps`;
  if (gN) gN.textContent = `N ≥ ${minN}`;
  if (gHit) gHit.textContent = `Hit ≥ ${fmt(minHit * 100, 0)}%`;
  if (note) {
    const ranked = (data?.ranked_live || []).join(", ") || "—";
    note.textContent =
      (data?.note_th || data?.note || "—") +
      ` · max live=${data?.max_live ?? "?"} · ranked: ${ranked} · คลิกแถวเพื่อวิเคราะห์`;
  }
  if (openHint) openHint.textContent = `open: ${data?.open ?? 0}` + (data?.enabled === false ? " · OFF" : "");
  if (indBody) {
    indBody.innerHTML = "";
    const rows = data?.indicators || [];
    if (!rows.length) {
      indBody.innerHTML = `<tr><td colspan="8" class="dec-empty">ยังไม่มีสถิติ — รอเงื่อนไขจาก 20 ระบบใน Lab</td></tr>`;
    } else {
      rows.forEach((r) => {
        const polN = r.policy_n > 0 ? r.policy_n : (r.closed ?? 0);
        const hit = fmt((r.hit_rate || 0) * 100, 1);
        const sideAcc = r.side_pick_n > 0 ? ` · pick ${fmt((r.side_pick_acc || 0) * 100, 0)}%` : "";
        const dualRef =
          r.dual_expect_bps != null
            ? `dual N=${r.closed ?? 0} exp=${fmt(r.dual_expect_bps, 1)}`
            : `dual N=${r.closed ?? 0}`;
        const tr = document.createElement("tr");
        tr.className = "lab-row-click";
        tr.title = "คลิกเพื่อวิเคราะห์ระบบนี้";
        tr.dataset.ind = r.indicator || "";
        const acts = [];
        if (r.status === "live") {
          if (r.updatable) {
            acts.push(`<button type="button" class="btn btn-sm btn-lab-update" data-ind="${escapeHtml(r.indicator)}">Update</button>`);
          }
          acts.push(`<button type="button" class="btn btn-sm btn-warn btn-lab-demote" data-ind="${escapeHtml(r.indicator)}">${
            r.demote_suggested ? "Demote!" : "Demote"
          }</button>`);
        } else if (r.status === "candidate") {
          if (r.promote_blocked) {
            acts.push(`<button type="button" class="btn btn-sm btn-warn btn-lab-promote" data-ind="${escapeHtml(r.indicator)}" data-force="1" title="${escapeHtml(r.row_light_th || "demote cool")}">force live?</button>`);
          } else {
            acts.push(`<button type="button" class="btn btn-sm btn-lab-promote" data-ind="${escapeHtml(r.indicator)}">→ live</button>`);
          }
          acts.push(`<button type="button" class="btn btn-sm btn-warn btn-lab-demote" data-ind="${escapeHtml(r.indicator)}">Demote</button>`);
        } else if (r.promote_blocked) {
          acts.push(`<button type="button" class="btn btn-sm btn-warn btn-lab-promote" data-ind="${escapeHtml(r.indicator)}" data-force="1" title="${escapeHtml(r.row_light_th || "demote cool")}">force?</button>`);
        } else {
          acts.push(`<button type="button" class="btn btn-sm btn-lab-promote" data-ind="${escapeHtml(r.indicator)}">promote</button>`);
        }
        const best =
          r.best_profile
            ? `${escapeHtml(r.best_profile)} ${fmt(r.best_tp_bps, 0)}/${fmt(r.best_sl_bps, 0)}`
            : "—";
        const live =
          r.live_tp_bps > 0
            ? `${escapeHtml(r.live_profile || "")} ${fmt(r.live_tp_bps, 0)}/${fmt(r.live_sl_bps, 0)}`
            : "—";
        const styleMeta = [r.style, r.ml_family].filter(Boolean).join(" · ");
        const pairs = (r.live_symbols && r.live_symbols.length
          ? r.live_symbols
          : (r.best_symbols || []).map((x) => x.symbol + (x.best_side ? "/" + x.best_side : ""))
        ).slice(0, 3);
        const pairTxt = pairs.length ? pairs.join(", ") : "—";
        const rowLight = r.row_light || (r.status === "live" ? "live" : r.status === "candidate" ? "candidate" : "lab");
        const rowTH = r.row_light_th || r.status || "lab";
        const queueable =
          rowLight === "active" || rowLight === "lab" || rowLight === "ready" ? " queueable" : "";
        tr.innerHTML = `<td>${escapeHtml(r.label_th || r.indicator)}<div class="news-meta">${escapeHtml(r.indicator || "")}${
          styleMeta ? " · " + escapeHtml(styleMeta) : ""
        } · pairs: ${escapeHtml(pairTxt)} · ${escapeHtml(dualRef)}${escapeHtml(sideAcc)}</div></td>
          <td class="lab-status-cell" title="${escapeHtml(rowTH)}">
            <span class="row-light ${escapeHtml(rowLight)}${queueable}"></span>
            <span class="lab-status-text">
              <b>${escapeHtml(r.status || "lab")}</b>
              <small>${escapeHtml(rowTH)}</small>
            </span>
          </td>
          <td>${polN}</td>
          <td>${hit}%</td>
          <td class="${Number(r.expect_bps) >= 0 ? "profit-pos" : "profit-neg"}">${fmt(r.expect_bps, 1)}</td>
          <td>${best}</td>
          <td>${live}</td>
          <td class="lab-acts">${acts.join(" ")}</td>`;
        tr.addEventListener("click", (ev) => {
          if (ev.target.closest(".btn-lab-promote, .btn-lab-demote, .btn-lab-update")) return;
          const ind = tr.dataset.ind;
          if (ind) openLabDetailPopup(ind);
        });
        indBody.appendChild(tr);
      });
      indBody.querySelectorAll(".btn-lab-promote").forEach((btn) => {
        btn.addEventListener("click", async (ev) => {
          ev.stopPropagation();
          const force = btn.getAttribute("data-force") === "1";
          await labPromote(btn.getAttribute("data-ind"), force);
        });
      });
      indBody.querySelectorAll(".btn-lab-demote").forEach((btn) => {
        btn.addEventListener("click", async (ev) => {
          ev.stopPropagation();
          await labDemote(btn.getAttribute("data-ind"));
        });
      });
      indBody.querySelectorAll(".btn-lab-update").forEach((btn) => {
        btn.addEventListener("click", async (ev) => {
          ev.stopPropagation();
          await labUpdateExit(btn.getAttribute("data-ind"));
        });
      });
      kickLabQueueChase();
    }
  }
  if (recentBody) {
    recentBody.innerHTML = "";
    const items = data?.recent || [];
    if (!items.length) {
      recentBody.innerHTML = `<tr><td colspan="7" class="dec-empty">ยังไม่มี shadow close</td></tr>`;
    } else {
      items.forEach((t) => {
        const cls = Number(t.profit_bps) >= 0 ? "profit-pos" : "profit-neg";
        const tr = document.createElement("tr");
        tr.innerHTML = `<td class="col-time">${escapeHtml(t.exit_ts || "")}</td>
          <td>${escapeHtml(t.indicator || "")}</td>
          <td>${escapeHtml(t.symbol || "")}</td>
          <td>${escapeHtml(t.side || "")}</td>
          <td class="${cls}">${fmt(t.profit_bps, 1)}</td>
          <td>${escapeHtml(t.exit_reason || "")}</td>
          <td>${escapeHtml(t.reason || "")}</td>`;
        recentBody.appendChild(tr);
      });
    }
  }
}

function renderJournal(data) {
  const tbody = document.getElementById("journal-body");
  const hint = document.getElementById("journal-hint");
  if (!tbody) return;
  tbody.innerHTML = "";
  const items = data?.items || [];
  const st = data?.stats || {};
  if (hint) {
    hint.textContent = items.length
      ? `${items.length} rows · net ${fmt(st.net_profit, 2)}`
      : "no closed trades";
  }
  if (st.by_strategy) renderStratStats(st.by_strategy);
  if (!items.length) {
    tbody.innerHTML = `<tr><td colspan="8" class="dec-empty">ยังไม่มีไม้ปิดใน journal</td></tr>`;
    return;
  }
  items.forEach((t) => {
    const cls = Number(t.profit) >= 0 ? "profit-pos" : "profit-neg";
    const tr = document.createElement("tr");
    tr.innerHTML = `<td class="col-time">${escapeHtml(t.close_time || "")}</td>
      <td>${t.ticket ?? ""}</td>
      <td>${escapeHtml(t.symbol || "")}</td>
      <td>${escapeHtml(t.side || "")}</td>
      <td>${fmt(t.lots, 2)}</td>
      <td class="${cls}">${fmt(t.profit, 2)}</td>
      <td>${escapeHtml(t.session || "")}</td>
      <td>${escapeHtml(t.strategy || "")}</td>`;
    tbody.appendChild(tr);
  });
}

function fmtHold(min) {
  const m = Number(min || 0);
  if (!m || m <= 0) return "—";
  if (m < 60) return fmt(m, 0) + "น";
  return fmt(m / 60, 1) + "ชม";
}

function renderStratStats(rows) {
  const tbody = document.getElementById("strat-stats-body");
  const rankBody = document.getElementById("strat-rank-body");
  if (tbody) {
    tbody.innerHTML = "";
    if (!rows || !rows.length) {
      tbody.innerHTML = `<tr><td colspan="10" class="dec-empty">ยังไม่มีสถิติแยก strategy</td></tr>`;
    } else {
      rows.forEach((r) => {
        const cls = Number(r.net_profit) >= 0 ? "profit-pos" : "profit-neg";
        const name = r.label_th || r.strategy || "";
        const tr = document.createElement("tr");
        tr.innerHTML = `<td>${escapeHtml(name)}<div class="news-meta">${escapeHtml(r.strategy || "")}</div></td>
          <td>${r.closed_trades ?? 0}</td>
          <td class="profit-pos">${r.wins ?? 0}</td>
          <td class="profit-neg">${r.losses ?? 0}</td>
          <td>${fmt(r.win_rate_pct, 0)}</td>
          <td class="${cls}">${fmt(r.net_profit, 2)}</td>
          <td>${fmtHold(r.avg_hold_min)}</td>
          <td class="profit-pos">${fmt(r.avg_win, 2)}</td>
          <td class="profit-neg">${fmt(r.avg_loss, 2)}</td>
          <td>${fmt(r.avg_r, 2)}</td>`;
        tbody.appendChild(tr);
      });
    }
  }
  if (rankBody) {
    rankBody.innerHTML = "";
    if (!rows || !rows.length) {
      rankBody.innerHTML = `<tr><td colspan="8" class="dec-empty">ยังไม่มีอันดับ — รอไม้ปิด</td></tr>`;
    } else {
      rows.forEach((r, i) => {
        const cls = Number(r.net_profit) >= 0 ? "profit-pos" : "profit-neg";
        const name = r.label_th || r.strategy || "";
        const rank = r.rank ?? i + 1;
        const medal = rank === 1 ? "🥇" : rank === 2 ? "🥈" : rank === 3 ? "🥉" : String(rank);
        const tr = document.createElement("tr");
        tr.innerHTML = `<td>${medal}</td>
          <td>${escapeHtml(name)}</td>
          <td class="profit-pos">${r.wins ?? 0}</td>
          <td class="profit-neg">${r.losses ?? 0}</td>
          <td>${fmt(r.win_rate_pct, 0)}%</td>
          <td class="${cls}">${fmt(r.net_profit, 2)}</td>
          <td>${fmtHold(r.avg_hold_min)}</td>
          <td>${fmt(r.avg_r, 2)}</td>`;
        rankBody.appendChild(tr);
      });
    }
  }
  const hint = document.getElementById("rank-hint");
  if (hint && rows && rows.length) {
    const top = rows[0];
    hint.textContent = `ที่ 1: ${top.label_th || top.strategy} · สะสม ${fmt(top.net_profit, 2)} · W${top.wins}/L${top.losses}`;
  }
}

let cachedGlossary = [];

function renderRoster(roster) {
  if (!roster) return;
  const methods = roster.methods || [];
  cachedGlossary = roster.glossary || [];
  setText("roster-priority", roster.priority_th ? "ลำดับ: " + roster.priority_th : "—");

  const mlEl = document.getElementById("methods-list");
  if (mlEl) {
    if (!methods.length) {
      mlEl.innerHTML = "";
      return;
    }
    mlEl.innerHTML = methods
      .map((m) => {
        const on = m.enabled ? "on" : "off";
        const tag = m.filter ? "filter" : "strat";
        const conf =
          m.filter
            ? m.id === "momentum_gate"
              ? `max ${fmt(m.conf, 2)}`
              : `|swap|≤${fmt(m.conf, 1)}`
            : `≥${fmt(m.conf, 2)}`;
        const title = escapeHtml(m.desc_th || m.name || m.id);
        return `<span class="ml-method ${on} ${tag}" title="${title}">
          <em>${m.filter ? "กรอง" : "#" + (m.priority || "—")}</em>
          <strong>${escapeHtml(m.name || m.id)}</strong>
          <span>${m.enabled ? "เปิด" : "ปิด"} · ${conf}</span>
        </span>`;
      })
      .join("");
  }
}

function openGlossaryPopup() {
  const gloss = cachedGlossary || [];
  if (!gloss.length) {
    Swal.fire({
      ...swalDark,
      icon: "info",
      title: "คำย่อ",
      text: "ยังไม่มีคำย่อ — รอโหลดจาก brain",
    });
    return;
  }
  const html =
    `<div class="glossary-popup">` +
    gloss
      .map(
        (g) =>
          `<div class="gloss-row"><code>${escapeHtml(g.abbr)}</code><span>${escapeHtml(g.th)}</span></div>`
      )
      .join("") +
    `</div>`;
  Swal.fire({
    ...swalDark,
    title: "คำย่อ / ความหมาย",
    html,
    width: Math.min(560, window.innerWidth - 32),
    confirmButtonText: "ปิด",
    customClass: { ...(swalDark.customClass || {}), popup: "joker-swal joker-swal-gloss" },
  });
}

async function loadJournal() {
  const session = document.getElementById("journal-session")?.value || "";
  const symbol = document.getElementById("journal-symbol")?.value || "";
  const strategy = document.getElementById("journal-strategy")?.value || "";
  const qs = new URLSearchParams();
  if (session) qs.set("session", session);
  if (symbol) qs.set("symbol", symbol);
  if (strategy) qs.set("strategy", strategy);
  const r = await softJSON("/api/journal?" + qs.toString());
  if (r.ok) renderJournal(r.data);
}

function fmt(n, d = 2) {
  if (n === undefined || n === null || Number.isNaN(n)) return "—";
  return Number(n).toFixed(d);
}

function escapeHtml(s) {
  return String(s)
    .replace(/&/g, "&amp;")
    .replace(/</g, "&lt;")
    .replace(/>/g, "&gt;")
    .replace(/"/g, "&quot;");
}

function setText(id, v) {
  const el = document.getElementById(id);
  if (!el) return;
  const s = v == null ? "" : String(v);
  if (el.textContent !== s) el.textContent = s;
}

let lastHealthKey = "";
function setHealth(text, cls) {
  const health = document.getElementById("health");
  if (!health) return;
  const key = (cls || "") + "|" + text;
  if (key === lastHealthKey) return;
  lastHealthKey = key;
  const icon =
    cls === "ok"
      ? "fa-circle-check"
      : cls === "warn"
        ? "fa-triangle-exclamation"
        : cls === "bad"
          ? "fa-circle-xmark"
          : "fa-circle-notch fa-spin";
  health.innerHTML = `<i class="fa-solid ${icon}"></i> ${escapeHtml(text)}`;
  health.className = "pill " + (cls || "");
}

let lastActKey = "";
function setActivity(act) {
  const root = document.getElementById("activity");
  const light = document.getElementById("act-light");
  const label = document.getElementById("act-label");
  const detail = document.getElementById("act-detail");
  const pctEl = document.getElementById("act-pct");
  if (!root || !light || !label) return;
  const a = act || {};
  const lightCls = a.light === "busy" ? "busy" : a.light === "offline" ? "offline" : "ok";
  let text = a.label_th || a.label || "—";
  let det = a.detail || "";
  if (Array.isArray(a.jobs) && a.jobs.length > 1) {
    det = a.jobs.map((j) => j.label_th || j.kind).filter(Boolean).join(" · ");
  }
  const pct = Number(a.pct) || 0;
  const key = lightCls + "|" + text + "|" + det + "|" + Math.round(pct);
  if (key === lastActKey) return;
  lastActKey = key;
  light.className = "act-light " + lightCls;
  label.textContent = text;
  if (detail) detail.textContent = det;
  root.title = [text, det].filter(Boolean).join(" — ");
  if (pctEl) {
    if (a.busy && pct > 0) {
      pctEl.hidden = false;
      pctEl.textContent = Math.round(pct) + "%";
    } else {
      pctEl.hidden = true;
      pctEl.textContent = "";
    }
  }
}

const tabLoaded = Object.create(null);
const renderCache = Object.create(null);
let activeTab = "overview";
let refreshSeq = 0;
let bootDone = false;

function setPaneLoading(tab, loading) {
  const pane = document.getElementById("tab-" + tab);
  if (!pane) return;
  // never re-show skeleton after that tab has loaded once
  if (loading && tabLoaded[tab]) return;
  pane.classList.toggle("is-loading", !!loading);
}

function setMetricsLoading(loading) {
  // shimmer only on first boot — periodic refresh must stay quiet
  if (loading && bootDone) return;
  document.getElementById("metrics-strip")?.classList.toggle("is-loading", !!loading);
}

/** Skip DOM rebuild when payload unchanged (stops table flicker). */
function renderIfChanged(key, payload, renderFn) {
  let fp;
  try {
    fp = typeof payload === "string" ? payload : JSON.stringify(payload);
  } catch (_) {
    fp = String(Date.now());
  }
  if (renderCache[key] === fp) return false;
  renderCache[key] = fp;
  renderFn();
  return true;
}

function switchTab(tab) {
  if (!tab) return;
  // legacy / deep links into Lab hub
  let labSub = null;
  if (tab === "pairs" || tab === "lab-pairs") {
    tab = "lab";
    labSub = "pairs";
  } else if (tab === "lab-console" || tab === "console") {
    tab = "lab";
    labSub = "console";
  } else if (tab === "lab-indicator" || tab === "lab-shadow") {
    tab = "lab";
    labSub = "indicator";
  }
  activeTab = tab;
  document.querySelectorAll("#main-tabs .tab").forEach((btn) => {
    const on = btn.dataset.tab === tab;
    btn.classList.toggle("active", on);
    btn.setAttribute("aria-selected", on ? "true" : "false");
  });
  document.querySelectorAll(".tab-pane").forEach((pane) => {
    const on = pane.dataset.tab === tab;
    pane.classList.toggle("active", on);
    if (on) pane.removeAttribute("hidden");
    else pane.setAttribute("hidden", "");
  });
  if (!tabLoaded[tab]) {
    setPaneLoading(tab, true);
  }
  if (tab === "settings" && !tabLoaded.settings) {
    loadSettingsTab();
  }
  if (tab === "agent") {
    loadAgentTab(false);
  }
  if (tab === "forecast") {
    loadForecast(false);
  }
  if (tab === "lab") {
    switchLabSub(labSub || activeLabSub || "indicator");
  } else {
    try {
      history.replaceState(null, "", "#" + tab);
    } catch (_) {}
  }
  // charts need resize after becoming visible
  if (tab === "charts" || tab === "ml") {
    setTimeout(() => window.dispatchEvent(new Event("resize")), 50);
  }
  if (tab === "charts") {
    loadProfitCalendar(false);
  }
}

let forecastSymbol = "";
let forecastBusy = false;
let forecastSymKey = "";

function forecastBaseLabel(sym) {
  const s = String(sym || "");
  return s.replace(/m$/i, "") || s;
}

function setForecastPairActive(sym) {
  document.querySelectorAll("#forecast-pair-grid .forecast-pair-card").forEach((btn) => {
    const on = btn.dataset.symbol === sym;
    btn.classList.toggle("active", on);
    btn.setAttribute("aria-selected", on ? "true" : "false");
  });
}

function patchForecastCard(btn, row) {
  if (!btn || !row) return;
  const dir = String(row.direction || "flat").toLowerCase();
  const sig = dir === "long" || dir === "short" ? dir : "flat";
  const dirTxt = sig === "long" ? "LONG" : sig === "short" ? "SHORT" : "FLAT";
  const confTxt = row.confidence != null ? `${fmt(row.confidence * 100, 0)}%` : "—";
  if (btn.dataset.dir !== sig) {
    btn.dataset.dir = sig;
    btn.classList.remove("sig-long", "sig-short", "sig-flat");
    btn.classList.add("sig-" + sig);
    const dirEl = btn.querySelector(".fp-dir");
    if (dirEl) dirEl.textContent = dirTxt;
  }
  const confEl = btn.querySelector(".fp-conf");
  if (confEl && confEl.textContent !== confTxt) confEl.textContent = confTxt;
}

function fillForecastBoard(board, symbolsFallback) {
  const grid = document.getElementById("forecast-pair-grid");
  if (!grid) return;
  let rows = Array.isArray(board) ? board.slice() : [];
  if (!rows.length && Array.isArray(symbolsFallback)) {
    rows = symbolsFallback.filter(Boolean).map((s) => ({ symbol: s, direction: "flat", confidence: 0 }));
  }
  if (!rows.length) {
    if (forecastSymKey !== "") {
      forecastSymKey = "";
      grid.innerHTML = `<div class="dec-empty" style="grid-column:1/-1">ยังไม่มีคู่จาก market</div>`;
    }
    return;
  }

  const symKey = rows.map((r) => r.symbol || "").join("|");
  const bySym = Object.create(null);
  rows.forEach((r) => {
    if (r.symbol) bySym[r.symbol] = r;
  });

  // same pair set → update colors/text in place (no remount / no flicker)
  if (symKey === forecastSymKey && grid.querySelector(".forecast-pair-card")) {
    grid.querySelectorAll(".forecast-pair-card").forEach((btn) => {
      const row = bySym[btn.dataset.symbol];
      if (row) patchForecastCard(btn, row);
    });
    setForecastPairActive(forecastSymbol);
    return;
  }

  forecastSymKey = symKey;
  const frag = document.createDocumentFragment();
  rows.forEach((r) => {
    const s = r.symbol || "";
    const base = r.base || forecastBaseLabel(s);
    const dir = String(r.direction || "flat").toLowerCase();
    const sig = dir === "long" || dir === "short" ? dir : "flat";
    const dirTxt = sig === "long" ? "LONG" : sig === "short" ? "SHORT" : "FLAT";
    const conf = r.confidence != null ? `${fmt(r.confidence * 100, 0)}%` : "—";
    const on = s === forecastSymbol;
    const btn = document.createElement("button");
    btn.type = "button";
    btn.className = `forecast-pair-card sig-${sig}${on ? " active" : ""}`;
    btn.setAttribute("role", "option");
    btn.dataset.symbol = s;
    btn.dataset.dir = sig;
    btn.setAttribute("aria-selected", on ? "true" : "false");
    btn.innerHTML = `<span class="fp-top">
        <span class="fp-base">${escapeHtml(base)}</span>
        <span class="fp-dir">${dirTxt}</span>
      </span>
      <span class="fp-raw">${escapeHtml(s)}</span>
      <span class="fp-conf">${conf}</span>`;
    frag.appendChild(btn);
  });
  grid.replaceChildren(frag);
}

function fillForecastSymbols(list) {
  const grid = document.getElementById("forecast-pair-grid");
  // don't wipe signal colors on periodic market refresh — only seed empty grid
  if (grid && grid.querySelector(".forecast-pair-card")) return;
  fillForecastBoard(null, list);
}

function renderForecast(data) {
  const dirEl = document.getElementById("forecast-dir");
  const dir = (data?.direction || "flat").toLowerCase();
  if (dirEl) {
    dirEl.textContent = dir === "long" ? "LONG" : dir === "short" ? "SHORT" : "FLAT";
    dirEl.className = "forecast-dir " + (dir === "long" || dir === "short" ? dir : "flat");
  }
  setText("forecast-symbol-label", data?.symbol || data?.base || "—");
  const conf = data?.confidence;
  setText(
    "forecast-conf",
    conf != null ? `มั่นใจ ${fmt(conf * 100, 0)}%` : "มั่นใจ —"
  );
  setText("forecast-summary", data?.summary_th || data?.error || "—");
  setText("forecast-score-long", data?.score_long != null ? fmt(data.score_long, 2) : "—");
  setText("forecast-score-short", data?.score_short != null ? fmt(data.score_short, 2) : "—");
  setText("forecast-disclaimer", data?.disclaimer_th || data?.note_th || "—");
  const flags = (data?.flags || []).join(", ");
  const hintBits = [];
  if (data?.bars != null) hintBits.push(`bars ${data.bars}`);
  if (data?.session) hintBits.push(data.session);
  if (data?.news_near) hintBits.push("news");
  if (flags) hintBits.push(flags);
  setText("forecast-hint", hintBits.length ? hintBits.join(" · ") : "เลือก 1 คู่ · รวม Lab + ML + pairs");
  setText("forecast-votes-hint", `โหวต ${data?.vote_n ?? (data?.votes || []).length} แหล่ง`);

  const body = document.getElementById("forecast-votes-body");
  if (body) {
    const votes = data?.votes || [];
    if (!votes.length) {
      body.innerHTML = `<tr><td colspan="6" class="dec-empty">ยังไม่มีโหวต — รอสัญญาณหรือเลือกคู่</td></tr>`;
    } else {
      body.innerHTML = votes
        .map((v) => {
          const side = (v.side || "flat").toLowerCase();
          const sideCls = side === "long" ? "profit-pos" : side === "short" ? "profit-neg" : "";
          const st = v.status ? ` · ${escapeHtml(v.status)}` : "";
          const fam = v.family ? ` · ${escapeHtml(v.family)}` : "";
          return `<tr>
            <td>${escapeHtml(v.label_th || v.source || "—")}<div class="news-meta">${escapeHtml(v.source || "")}${st}${fam}</div></td>
            <td class="${sideCls}">${escapeHtml(side.toUpperCase())}</td>
            <td>${fmt(v.weight, 2)}</td>
            <td>${fmt((v.confidence || 0) * 100, 0)}%</td>
            <td>${fmt(v.score, 2)}</td>
            <td>${escapeHtml(v.detail_th || "")}</td>
          </tr>`;
        })
        .join("");
    }
  }
  if (Array.isArray(data?.board) || Array.isArray(data?.symbols)) {
    fillForecastBoard(data.board, data.symbols);
  }
  tabLoaded.forecast = true;
}

async function loadForecast(force) {
  if (forecastBusy) return;
  const sym = forecastSymbol || "";
  forecastBusy = true;
  try {
    const qs = sym ? "?symbol=" + encodeURIComponent(sym) : "";
    const r = await softJSON("/api/forecast" + qs);
    if (!r.ok) {
      setText("forecast-summary", r.error || "forecast unavailable");
      if (Array.isArray(r.data?.board) || Array.isArray(r.data?.symbols)) {
        fillForecastBoard(r.data.board, r.data.symbols);
      }
      return;
    }
    if (force || activeTab === "forecast") {
      renderIfChanged("forecast:" + (sym || "_"), r.data, () => renderForecast(r.data));
      fillForecastBoard(r.data.board, r.data.symbols);
      setForecastPairActive(sym || r.data?.symbol || "");
      tabLoaded.forecast = true;
    }
  } finally {
    forecastBusy = false;
    setPaneLoading("forecast", false);
  }
}

document.getElementById("forecast-pair-grid")?.addEventListener("click", (ev) => {
  const btn = ev.target.closest(".forecast-pair-card");
  if (!btn) return;
  const sym = btn.dataset.symbol || "";
  if (!sym || sym === forecastSymbol) {
    if (sym) loadForecast(true);
    return;
  }
  forecastSymbol = sym;
  setForecastPairActive(sym);
  loadForecast(true);
});
document.getElementById("btn-forecast-refresh")?.addEventListener("click", () => loadForecast(true));

async function loadSettingsTab() {
  setPaneLoading("settings", true);
  const r = await softJSON("/api/settings");
  if (r.ok) {
    fillSettingsForm(r.data);
    tabLoaded.settings = true;
  }
  setPaneLoading("settings", false);
}

function renderAgentGates(gates, settings) {
  const el = document.getElementById("agent-gates");
  if (!el) return;
  const g = gates || {};
  const s = settings || {};
  const items = [
    ["regime", g.regime_gate ?? s.enable_regime_gate],
    ["pairs EV", g.pairs_live_require_ev ?? s.pairs_live_require_ev],
    ["promote FDR", g.promote_fdr ?? s.promote_fdr],
    ["walk-forward", g.require_walk_forward ?? s.require_walk_forward],
    ["WF passed", g.walk_forward_passed],
  ];
  el.innerHTML = items
    .map(([label, on]) => `<span class="agent-gate ${on ? "on" : "off"}">${escapeHtml(label)}: ${on ? "ON" : "OFF"}</span>`)
    .join("");
}

function renderAgentAnalyze(d) {
  if (!d) return;
  const v = String(d.verdict || "wait");
  const verd = document.getElementById("agent-verdict");
  if (verd) {
    verd.textContent = v;
    verd.className = "agent-verdict " + (v === "armed" || v === "paper" || v === "wait" ? v : "blocked");
  }
  setText("agent-verdict-th", d.verdict_th || "—");
  const why = Array.isArray(d.why_no_trade) ? d.why_no_trade.join(" · ") : "—";
  setText("agent-why", why || "—");
  const reg = d.regime || {};
  setText("agent-regime", reg.label || "—");
  setText("agent-regime-explain", reg.explain || "—");
  const wf = d.walk_forward || {};
  setText(
    "agent-wf",
    wf.passed ? `PASS ${fmt((wf.hit_rate || 0) * 100, 0)}%` : `FAIL ${fmt((wf.hit_rate || 0) * 100, 0)}%`
  );
  const book = d.book || {};
  const shadow = book.shadow_live || [];
  const pairsLive = book.pairs_live || [];
  setText("agent-shadow-live", shadow.length ? shadow.join(", ") : "0");
  setText("agent-pairs-live", pairsLive.length ? pairsLive.join(", ") : "0");
  const st = d.settings || {};
  setText("agent-paper", st.paper_mode ? "ON" : "OFF");
  const m = d.market || {};
  setText("agent-ea", m.ea_status || (d.health && d.health.ea_online ? "online" : "—"));
  setText("agent-ts", d.ts ? new Date(d.ts).toLocaleString() : "—");
  renderAgentGates(d.gates, st);

  const tbody = document.getElementById("agent-pairs-body");
  if (tbody) {
    const rows = book.top_pairs_recent || [];
    tbody.innerHTML = rows.length
      ? rows
          .map((p) => {
            const cls = Number(p.expect_bps) >= 0 ? "profit-pos" : "profit-neg";
            return `<tr><td>${escapeHtml(p.key || "")}</td><td>${escapeHtml(p.status || "")}</td>
              <td>${p.n ?? 0}</td><td>${fmt((p.hit || 0) * 100, 0)}%</td>
              <td class="${cls}">${fmt(p.expect_bps, 2)}</td></tr>`;
          })
          .join("")
      : `<tr><td colspan="5" class="dec-empty">ยังไม่มีข้อมูล pairs</td></tr>`;
  }
}

async function loadAgentPlaybooks() {
  const r = await softJSON("/api/agent/playbooks?limit=30");
  const tbody = document.getElementById("agent-playbooks-body");
  if (!tbody) return;
  if (!r.ok) {
    tbody.innerHTML = `<tr><td colspan="5" class="dec-empty">${escapeHtml(r.error || "load failed")}</td></tr>`;
    return;
  }
  const items = (r.data && r.data.items) || [];
  tbody.innerHTML = items.length
    ? items
        .map((p) => {
          const t = p.ts ? new Date(p.ts).toLocaleString() : "—";
          const tags = Array.isArray(p.tags) ? p.tags.join(",") : "";
          return `<tr><td>${escapeHtml(t)}</td><td>${escapeHtml(p.mode || "")}</td>
            <td>${escapeHtml(p.title || "")}</td><td>${escapeHtml(p.outcome || "")}</td>
            <td>${escapeHtml(tags)}</td></tr>`;
        })
        .join("")
    : `<tr><td colspan="5" class="dec-empty">ยังไม่มี playbook</td></tr>`;
}

async function loadAgentTab(force) {
  setPaneLoading("agent", true);
  const r = await softJSON("/api/agent/analyze", { timeoutMs: 10000 });
  if (r.ok) {
    renderAgentAnalyze(r.data);
    tabLoaded.agent = true;
  }
  await loadAgentPlaybooks();
  setPaneLoading("agent", false);
}

// MCP board is view-only — command from Cursor. Refresh pulls latest analyze + playbooks.
document.getElementById("btn-agent-analyze")?.addEventListener("click", () => loadAgentTab(true));

document.getElementById("main-tabs")?.addEventListener("click", (ev) => {
  const btn = ev.target.closest(".tab");
  if (!btn) return;
  switchTab(btn.dataset.tab);
});

let refreshInFlight = false;

async function refresh() {
  if (refreshInFlight) return;
  refreshInFlight = true;
  const errors = [];
  const seq = ++refreshSeq;
  const tab = activeTab;
  const firstPaint = !bootDone;
  if (firstPaint) {
    setMetricsLoading(true);
    if (!tabLoaded[tab]) setPaneLoading(tab, true);
  }

  try {
  const h = await softJSON("/api/health", { timeoutMs: 4000 });
  if (!h.ok) {
    setHealth("offline: " + h.error, "bad");
    if (firstPaint) {
      setMetricsLoading(false);
      setPaneLoading(tab, false);
    }
    return;
  }
  const hh = h.data || {};
  if (hh.ea_online === false || hh.ok === false) {
    const age = hh.market_age_sec != null && hh.market_age_sec >= 0 ? Math.round(hh.market_age_sec) + "s" : "?";
    setHealth("STALE " + age, "bad");
  } else {
    setHealth("online", "ok");
  }
  if (hh.activity) setActivity(hh.activity);

  // Core APIs first — paint Overview even while Lab backfill saturates SQLite
  const [statusR, marketR, newsR, decR, consoleR] = await Promise.all([
    softJSON("/api/status", { timeoutMs: 8000 }),
    softJSON("/api/market", { timeoutMs: 5000 }),
    softJSON("/api/news", { timeoutMs: 5000 }),
    softJSON("/api/decisions", { timeoutMs: 5000 }),
    softJSON("/api/console?limit=120", { timeoutMs: 5000 }),
  ]);
  if (seq !== refreshSeq) return;

  if (consoleR.ok) {
    renderConsole(consoleR.data.lines || []);
    if (consoleR.data.activity) setActivity(consoleR.data.activity);
  } else if (statusR.ok && statusR.data.console) {
    renderConsole(statusR.data.console);
  }

  if (statusR.ok) {
    const status = statusR.data;
    if (status.activity) setActivity(status.activity);
    setText("equity", fmt(status.equity));
    setText("balance", fmt(status.balance));
    setText("heat", fmt(status.heat_pct, 3) + "%");
    setText("open", status.open_trades ?? "—");
    setText("ea-state", status.ea?.state || (status.halted ? "halted" : "—"));
    const haltOn = !!(status.halted || status.ea?.state === "halted");
    const testBtn = document.getElementById("btn-test-buy");
    if (testBtn) {
      testBtn.disabled = haltOn;
      testBtn.title = haltOn
        ? "EA daily halt — ไม่รับออเดอร์ใหม่จนกว่าจะพ้นวัน/ปลด halt"
        : "ส่ง test buy (demo)";
      testBtn.classList.toggle("btn-disabled", haltOn);
    }
    let brainNote = status.brain_note || "—";
    if (haltOn) {
      brainNote = "⛔ DAILY HALT — EA หยุดรับไม้ใหม่ · " + brainNote;
    }
    setText("brain-note", brainNote);
    setText(
      "last-eval",
      status.last_eval
        ? new Date(status.last_eval).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit", second: "2-digit" })
        : "—"
    );
    const ts = status.trade_stats || {};
    setText("history-bars", status.history_bars != null ? String(status.history_bars) : "—");

    const sig = status.last_signal || {};
    setText("sig-action", sig.action || "—");
    setText("sig-symbol", sig.symbol || "—");
    setText("sig-legs", sig.legs || "—");
    setText("sig-strategy", sig.strategy || "—");
    setText("sig-conf", sig.confidence != null ? fmt(sig.confidence, 3) : "—");
    setText("sig-reasons", sig.reasons || "—");

    const ex = status.last_exit || {};
    setText("exit-action", ex.action || "—");
    setText("exit-symbol", ex.symbol || "—");
    setText("exit-legs", ex.legs || "—");
    setText("exit-reasons", ex.reasons || "ยังไม่มีเหตุปิด");
    const watches = status.exit_watch || [];
    setText(
      "exit-watch",
      watches.length ? "รอกำไร: " + watches.join(" · ") : "ไม่มี basket ที่ hold_for_profit"
    );
    setText("paper-hint", status.paper_mode ? "PAPER MODE" : "live");
    const healthEl = document.getElementById("health");
    if (status.paper_mode && healthEl && healthEl.className.indexOf("bad") < 0) {
      setHealth("PAPER", "warn");
    }

    renderIfChanged("strat", ts.by_strategy || [], () => renderStratStats(ts.by_strategy || []));
    renderIfChanged("roster", status.strategies || {}, () => renderRoster(status.strategies || {}));
    renderPositions(status.positions || []);
    if (status.halted) {
      setHealth("DAILY HALT", "warn");
    }
    const wrHint =
      ts.wins != null
        ? `W${ts.wins}/L${ts.losses ?? 0} · ${fmt(ts.win_rate_pct, 0)}%`
        : fmt(ts.win_rate_pct, 0) + "% · " + (ts.closed_trades ?? 0);
    setText("trade-stats", wrHint);
    tabLoaded.overview = true;
  } else {
    errors.push(statusR.error);
  }

  if (marketR.ok) {
    renderMarket(marketR.data.symbols || []);
    const msyms = (marketR.data.symbols || []).map((s) => s.symbol || s.Symbol).filter(Boolean);
    if (msyms.length) fillForecastSymbols(msyms);
    tabLoaded.market = true;
  } else {
    errors.push(marketR.error);
  }

  // Unblock UI immediately after core paint (don't wait for slow Lab/SQLite)
  setMetricsLoading(false);
  tabLoaded.overview = true;
  setPaneLoading("overview", false);
  setPaneLoading(activeTab, false);
  bootDone = true;

  if (activeTab === "agent") {
    // keep MCP board fresh while viewing (view-only)
    softJSON("/api/agent/analyze", { timeoutMs: 8000 }).then((r) => {
      if (r.ok && activeTab === "agent") renderAgentAnalyze(r.data);
    });
    softJSON("/api/agent/playbooks?limit=30", { timeoutMs: 5000 }).then((r) => {
      if (r.ok && activeTab === "agent") {
        const tbody = document.getElementById("agent-playbooks-body");
        if (!tbody) return;
        const items = r.data.items || [];
        tbody.innerHTML = items.length
          ? items
              .map((p) => {
                const t = p.ts ? new Date(p.ts).toLocaleString() : "—";
                const tags = Array.isArray(p.tags) ? p.tags.join(",") : "";
                return `<tr><td>${escapeHtml(t)}</td><td>${escapeHtml(p.mode || "")}</td>
                  <td>${escapeHtml(p.title || "")}</td><td>${escapeHtml(p.outcome || "")}</td>
                  <td>${escapeHtml(tags)}</td></tr>`;
              })
              .join("")
          : `<tr><td colspan="5" class="dec-empty">ยังไม่มี playbook</td></tr>`;
      }
    });
  }
  const needLab = activeTab === "lab" || !tabLoaded.lab;
  const needPairs = activeTab === "lab" || activeTab === "pairs" || !tabLoaded.pairs;
  const needML = activeTab === "ml" || !tabLoaded.ml;
  const needCharts = activeTab === "charts" || !tabLoaded.charts;
  const needJournal = activeTab === "journal" || !tabLoaded.journal;

  const heavy = await Promise.all([
    softJSON("/api/corr", { timeoutMs: 6000 }),
    needML ? softJSON("/api/ml", { timeoutMs: 6000 }) : Promise.resolve({ ok: false, skip: true }),
    needML ? softJSON("/api/ml/decision", { timeoutMs: 8000 }) : Promise.resolve({ ok: false, skip: true }),
    needCharts ? softJSON("/api/charts", { timeoutMs: 8000 }) : Promise.resolve({ ok: false, skip: true }),
    needJournal ? softJSON("/api/journal", { timeoutMs: 8000 }) : Promise.resolve({ ok: false, skip: true }),
    needLab ? softJSON("/api/lab", { timeoutMs: 10000 }) : Promise.resolve({ ok: false, skip: true }),
    needPairs ? softJSON("/api/pairs-lab", { timeoutMs: 10000 }) : Promise.resolve({ ok: false, skip: true }),
  ]);
  if (seq !== refreshSeq) return;
  const [corrR, mlR, mlDecR, chartsR, journalR, labR, pairsLabR] = heavy;

  if (corrR.ok) {
    renderIfChanged("corr", corrR.data.matrix || {}, () => renderCorr(corrR.data.matrix || {}));
  } else if (!corrR.skip) {
    const corrEl = document.getElementById("corr");
    if (corrEl && corrEl.textContent.indexOf("unavailable") < 0) {
      corrEl.textContent = "corr unavailable: " + corrR.error;
    }
    errors.push(corrR.error);
  }

  if (chartsR.ok) {
    renderIfChanged("charts", chartsR.data, () => renderCharts(chartsR.data));
    tabLoaded.charts = true;
  } else if (!chartsR.skip) {
    setText("charts-hint", "charts unavailable: " + chartsR.error);
    errors.push(chartsR.error);
  }

  if (activeTab === "charts") {
    loadProfitCalendar(false);
  }

  if (activeTab === "forecast") {
    loadForecast(false);
  }

  if (journalR.ok) {
    renderIfChanged("journal", journalR.data, () => renderJournal(journalR.data));
    tabLoaded.journal = true;
  }

  if (labR.ok) {
    renderIfChanged("lab", labR.data, () => renderLab(labR.data));
    tabLoaded.lab = true;
  }

  if (pairsLabR.ok) {
    renderIfChanged("pairsLab", pairsLabR.data, () => renderPairsLab(pairsLabR.data));
    tabLoaded.pairs = true;
  }

  if (mlDecR.ok) {
    renderIfChanged("mldec", mlDecR.data, () => renderMLDecision(mlDecR.data));
    tabLoaded.ml = true;
  } else if (!mlDecR.skip) {
    setText("ml-decision-hint", "ml decision unavailable");
  }

  if (newsR.ok) {
    const news = newsR.data;
    renderIfChanged("news", news.upcoming || [], () => {
      const ul = document.getElementById("news-list");
      if (!ul) return;
      ul.innerHTML = "";
      (news.upcoming || []).forEach((e) => {
        const li = document.createElement("li");
        const bits = [];
        if (e.forecast) bits.push("F " + e.forecast);
        if (e.previous) bits.push("P " + e.previous);
        if (e.actual) bits.push("A " + e.actual);
        const surprise =
          e.actual && e.forecast
            ? `<span class="news-surprise"> · actual vs forecast</span>`
            : "";
        li.innerHTML = `<span class="tag ${e.impact}">${e.impact}</span>
          <strong>${escapeHtml(e.currency)}</strong> ${escapeHtml(e.title)}
          <div class="news-meta">${escapeHtml(e.time || "")}${
            bits.length ? " · " + escapeHtml(bits.join(" · ")) : ""
          }${surprise}</div>`;
        ul.appendChild(li);
      });
      if (!(news.upcoming || []).length) {
        ul.innerHTML = "<li>No upcoming events in calendar.json</li>";
      }
    });
  } else {
    const ul = document.getElementById("news-list");
    if (ul && ul.innerHTML.indexOf("unavailable") < 0) {
      ul.innerHTML = "<li>news unavailable</li>";
    }
    errors.push(newsR.error);
  }

  if (mlR && !mlR.ok && !mlR.skip) {
    errors.push(mlR.error);
  }

  if (needCharts) {
    const btR = await softJSON("/api/backtest", { timeoutMs: 6000 });
    if (btR.ok) {
      const b = btR.data;
      const chartsHint = document.getElementById("charts-hint");
      if (chartsHint && b) {
        const next = b.ok
          ? `BT ${b.pair || "—"} · ${b.trades || 0}t · WR ${fmt(b.win_rate_pct, 0)}%`
          : b.note || "M5 · z · equity";
        if (chartsHint.textContent !== next) chartsHint.textContent = next;
      }
    }
  }

  if (decR.ok) {
    const rawItems = decR.data.items || [];
    const items = [...rawItems]
      .sort((a, b) => String(b.ts || "").localeCompare(String(a.ts || "")))
      .slice(0, 80);
    renderIfChanged("decisions", items, () => {
      const tbody = document.getElementById("decisions-body");
      if (!tbody) return;
      tbody.innerHTML = "";
      items.forEach((d) => {
        const why = d.explain && d.explain.length ? d.explain.join(" · ") : d.reasons || "";
        const decision = (d.decision || "").toLowerCase();
        const pillClass = ["buy", "sell", "basket", "skip", "error"].includes(decision)
          ? decision
          : "skip";
        const tr = document.createElement("tr");
        tr.innerHTML = `
          <td class="col-time">${escapeHtml(d.ts || "")}</td>
          <td>${escapeHtml(d.event || "")}</td>
          <td><span class="pill-dec ${pillClass}">${escapeHtml(d.decision || "—")}</span></td>
          <td>${escapeHtml(d.symbol || "—")}</td>
          <td>${escapeHtml(d.strategy || "—")}</td>
          <td class="col-conf">${fmt(d.confidence, 3)}</td>
          <td class="col-reason" title="${escapeHtml(why)}">${escapeHtml(why || "—")}</td>`;
        tbody.appendChild(tr);
      });
      if (!items.length) {
        tbody.innerHTML = `<tr><td colspan="7" class="dec-empty">ยังไม่มี decision — รอ EA เขียน market.json</td></tr>`;
      }
    });
  } else {
    errors.push(decR.error);
  }

  if (errors.length && !document.getElementById("health")?.className.includes("ok")) {
    setHealth("partial: " + errors[0], "bad");
  }

  setMetricsLoading(false);
  ["overview", "ml", "charts", "market", "journal", "lab", "forecast"].forEach((t) => {
    if (tabLoaded[t]) setPaneLoading(t, false);
  });
  if (tabLoaded[activeTab]) setPaneLoading(activeTab, false);
  bootDone = true;
  } finally {
    refreshInFlight = false;
  }
}

const chartTheme = {
  color: "#8fa3b8",
  grid: "rgba(42,53,66,0.8)",
  tick: "#8fa3b8",
};
const palette = ["#3dd6c6", "#5bd67b", "#f0b429", "#7aa2ff", "#ff6b6b"];
let priceChart, zChart, equityChart, ddChart, dailyChart, stratChart, sessionChart, holdChart;
let liveEqChart;
let mlProbChart, mlContribChart;
let selectedMLCandId = null;

function confVsTh(c) {
  if (c == null) return "—";
  const th = c.conf_threshold != null ? c.conf_threshold : null;
  // idle / no signal yet — 0.00 was misleading (not a failed gate)
  if (c.conf_pending) {
    const thTxt = th != null && th > 0 ? fmt(th, 2) : "—";
    return `<span class="news-meta">— / ${thTxt} <span title="ยังไม่มีสัญญาณให้คะแนน">รอสัญญาณ</span></span>`;
  }
  if (c.confidence == null) return "—";
  if (th == null || th <= 0) return fmt(c.confidence, 3);
  const ok = !!c.conf_ok;
  const gap = c.conf_gap != null ? c.conf_gap : c.confidence - th;
  const gapTxt = ok ? `+${fmt(gap, 3)}` : fmt(gap, 3);
  return `${fmt(c.confidence, 3)} / ${fmt(th, 2)} <span class="${ok ? "profit-pos" : "profit-neg"}">${gapTxt}</span>`;
}

function renderMLFamiliesStrip(families) {
  const el = document.getElementById("ml-families-strip");
  if (!el) return;
  if (!families || !families.length) {
    el.innerHTML = "";
    return;
  }
  el.innerHTML = families
    .map((f) => {
      const low = (f.samples || 0) === 0 ? " fam-low" : "";
      const uses = (f.uses || []).join(", ");
      return `<div class="ml-fam-card${low}">
        <strong>${escapeHtml(f.id || "")}</strong>
        <span>${escapeHtml(f.model || "—")} · ${f.samples ?? 0} smp</span>
        <span class="news-meta">${escapeHtml(f.label_th || "")}${uses ? " · " + uses : ""}</span>
      </div>`;
    })
    .join("");
}

function renderMLIntentChips(data) {
  const el = document.getElementById("ml-intent-chips");
  if (!el) return;
  const ic = data.intent_counts || {};
  const items = [
    ["enter", ic.enter || 0, "เข้าได้"],
    ["skip", ic.skip || 0, "conf ต่ำ"],
    ["watch", ic.watch || 0, "รอดู"],
    ["blocked", ic.blocked || 0, "บล็อก"],
  ];
  const intentHtml = items
    .map(
      ([k, n, label]) =>
        `<span class="ml-chip intent-${k}">${label} <strong>${n}</strong></span>`
    )
    .join("");
  const reasons = data.block_reasons || [];
  const reasonHtml = reasons.length
    ? reasons
        .slice(0, 6)
        .map(
          (r) =>
            `<span class="ml-chip muted" title="${escapeHtml(r.key || "")}">${escapeHtml(
              r.label_th || r.key || ""
            )} <strong>${r.count ?? 0}</strong></span>`
        )
        .join("")
    : `<span class="ml-chip muted">ไม่มีเหตุ skip/watch/block</span>`;
  el.innerHTML = intentHtml + reasonHtml;
}

function renderMLDecision(data) {
  if (!data) return;
  const hint = document.getElementById("ml-decision-hint");
  if (hint) {
    const ic = data.intent_counts || {};
    hint.textContent = data.ok
      ? `${data.candidates?.length || 0} setups · enter ${ic.enter || 0} · news ${data.news_near ? "near" : "clear"}`
      : data.note || "waiting";
  }
  const smp =
    data.samples_total != null
      ? data.samples_total
      : data.samples != null
        ? data.samples
        : null;
  setText("ml-dec-model", (data.model || "—") + (smp != null ? ` · ${smp}smp` : ""));
  const thMap = data.thresholds || {};
  const thHint = Object.keys(thMap).length
    ? Object.entries(thMap)
        .map(([k, v]) => `${k.replace(/_/g, " ").slice(0, 8)} ${fmt(v, 2)}`)
        .join(" · ")
    : fmt(data.threshold, 2);
  setText("ml-dec-th", thHint);
  setText("ml-dec-session", data.session || "—");
  setText(
    "ml-dec-top",
    data.top_intent
      ? `${data.top_intent}: ${data.top_would_do || ""}`
      : "—"
  );
  setText("ml-summary-th", data.summary_th || data.note || "—");
  renderMLFamiliesStrip(data.families || []);
  renderMLIntentChips(data);

  const cands = data.candidates || [];
  if (!selectedMLCandId || !cands.find((c) => c.id === selectedMLCandId)) {
    selectedMLCandId = cands[0]?.id || null;
  }
  const selected = cands.find((c) => c.id === selectedMLCandId) || cands[0];
  setText("ml-cand-plain", selected?.plain_th || "เลือกเคสจากตารางเพื่ออ่านคำอธิบาย");

  const tbody = document.getElementById("ml-candidates-body");
  if (tbody) {
    tbody.innerHTML = "";
    if (!cands.length) {
      tbody.innerHTML = `<tr><td colspan="8" class="dec-empty">ยังไม่มี candidate</td></tr>`;
    } else {
      cands.forEach((c) => {
        const tr = document.createElement("tr");
        if (c.id === selectedMLCandId) tr.classList.add("active", "ml-cand-row");
        else tr.classList.add("ml-cand-row");
        tr.style.cursor = "pointer";
        const za =
          c.zscore != null && c.zscore !== 0
            ? "z " + fmt(c.zscore, 2)
            : c.arb_bps
              ? "arb " + fmt(c.arb_bps, 2)
              : "—";
        const fam =
          c.family
            ? `${escapeHtml(c.family)}<div class="news-meta">${c.family_samples ?? 0} smp</div>`
            : "—";
        tr.innerHTML = `<td>${escapeHtml(c.setup || c.id)}</td>
          <td>${escapeHtml(c.strategy || "")}</td>
          <td>${fam}</td>
          <td>${escapeHtml(c.label || "—")}</td>
          <td class="col-conf">${confVsTh(c)}</td>
          <td class="intent-${escapeHtml(c.intent || "watch")}">${escapeHtml(c.intent || "—")}</td>
          <td class="col-reason">${escapeHtml(c.would_do || "")}</td>
          <td>${za}</td>`;
        tr.addEventListener("click", () => {
          selectedMLCandId = c.id;
          renderMLDecision(data);
        });
        tbody.appendChild(tr);
      });
    }
  }

  const fbody = document.getElementById("ml-features-body");
  if (fbody) {
    fbody.innerHTML = "";
    const featMeaning = {
      zscore: "z = คะแนนห่างราคาจากค่าเฉลี่ยกี่เท่าของความผันผวน",
      corr_break: "corr break = ความสัมพันธ์คู่เงินแตกผิดปกติ",
      arb_bps: "arb = ช่องว่างอาบิทราจ (จุดต่อหมื่น)",
      ret: "ret = ผลตอบแทนแท่งล่าสุด (ทิศราคา)",
      news_near: "news = ใกล้ช่วงข่าวสำคัญ (0/1)",
      spread: "spread = ค่าสเปรดโบรกเกอร์ (แพง = ฉุด)",
      momentum: "momentum = แรงราคาช่วงสั้นที่สวน mean-revert · สูง = อย่าเข้า pairs",
      range_pos: "range_pos = แรงทะลุเทียบ ATR · ใช้กับ breakout",
      surprise: "surprise = ข่าว actual−forecast มีทิศ · ใช้กับ news fade",
      hold_cost: "hold_cost = ต้นทุนถือโดยประมาณจากสเปรด/สวอป (0–1)",
      session_h: "session_h = ชั่วโมงเซสชัน UTC (บริบทเวลา)",
      bias: "bias = ค่าเอนเอียงพื้นฐานของโมเดล",
    };
    (selected?.features || []).forEach((f) => {
      const tr = document.createElement("tr");
      const cls = Number(f.contrib) >= 0 ? "profit-pos" : "profit-neg";
      const mean = featMeaning[f.name] || f.name;
      tr.innerHTML = `<td title="${escapeHtml(mean)}">${escapeHtml(f.name)}<div class="news-meta">${escapeHtml(mean)}</div></td>
        <td>${fmt(f.value, 4)}</td>
        <td>${fmt(f.weight, 4)}</td>
        <td class="${cls}">${fmt(f.contrib, 4)}</td>`;
      fbody.appendChild(tr);
    });
    if (!(selected?.features || []).length) {
      fbody.innerHTML = `<tr><td colspan="4" class="dec-empty">เลือก setup จากตาราง</td></tr>`;
    }
  }

  const probs = selected
    ? [selected.p_long || 0, selected.p_flat || 0, selected.p_short || 0]
    : [0, 0, 0];
  mlProbChart = upsertLineChart(mlProbChart, "chart-ml-probs", {
    type: "bar",
    data: {
      labels: ["long", "flat", "short"],
      datasets: [
        {
          label: selected?.setup || "probs",
          data: probs,
          backgroundColor: ["#4fd18b", "#8b9aab", "#ff6b6b"],
          borderWidth: 0,
        },
      ],
    },
    options: {
      ...chartDefaults(),
      plugins: { legend: { display: false } },
      scales: {
        x: { ticks: { color: chartTheme.tick }, grid: { display: false } },
        y: { min: 0, max: 1, ticks: { color: chartTheme.tick }, grid: { color: chartTheme.grid } },
      },
    },
  });

  const feats = (selected?.features || []).filter((f) => f.name !== "bias");
  mlContribChart = upsertLineChart(mlContribChart, "chart-ml-contrib", {
    type: "bar",
    data: {
      labels: feats.map((f) => f.name),
      datasets: [
        {
          label: "contrib",
          data: feats.map((f) => f.contrib),
          backgroundColor: feats.map((f) => (f.contrib >= 0 ? "rgba(79,209,139,0.7)" : "rgba(255,107,107,0.7)")),
          borderWidth: 0,
        },
      ],
    },
    options: {
      ...chartDefaults(),
      indexAxis: "y",
      plugins: { legend: { display: false } },
      scales: {
        x: { ticks: { color: chartTheme.tick }, grid: { color: chartTheme.grid } },
        y: { ticks: { color: chartTheme.tick, font: { size: 10 } }, grid: { display: false } },
      },
    },
  });
}

function chartDefaults() {
  const isNarrow = window.matchMedia("(max-width: 560px)").matches;
  return {
    responsive: true,
    maintainAspectRatio: false,
    animation: false,
    plugins: {
      legend: {
        display: !isNarrow,
        labels: { color: chartTheme.color, boxWidth: 10, font: { size: 10 } },
      },
    },
    scales: {
      x: {
        ticks: { color: chartTheme.tick, maxRotation: 0, autoSkip: true, maxTicksLimit: isNarrow ? 4 : 6 },
        grid: { color: chartTheme.grid },
      },
      y: {
        ticks: { color: chartTheme.tick, font: { size: 10 } },
        grid: { color: chartTheme.grid },
      },
    },
  };
}

function upsertLineChart(existing, canvasId, config) {
  const canvas = document.getElementById(canvasId);
  if (!canvas || typeof Chart === "undefined") return existing;
  if (existing) {
    if (existing.config?.type && config.type && existing.config.type !== config.type) {
      existing.destroy();
      return new Chart(canvas.getContext("2d"), config);
    }
    existing.data = config.data;
    existing.options = { ...existing.options, ...config.options };
    existing.update("none");
    return existing;
  }
  return new Chart(canvas.getContext("2d"), config);
}

function renderMarket(symbols) {
  const tbody = document.getElementById("market-body");
  if (!tbody) return;
  const key = symbols.map((s) => s.symbol).join("|");
  if (tbody.dataset.keys === key && tbody.children.length === symbols.length) {
    symbols.forEach((s, i) => {
      const tr = tbody.children[i];
      if (!tr) return;
      const cells = [s.symbol, fmt(s.bid, 5), fmt(s.ask, 5), fmt(s.spread, 1), fmt(s.ret_m5, 6), String(s.trades ?? 0)];
      cells.forEach((v, j) => {
        if (tr.children[j] && tr.children[j].textContent !== v) tr.children[j].textContent = v;
      });
    });
    return;
  }
  tbody.dataset.keys = key;
  tbody.innerHTML = "";
  symbols.forEach((s) => {
    const tr = document.createElement("tr");
    tr.innerHTML = `<td>${s.symbol}</td><td>${fmt(s.bid, 5)}</td><td>${fmt(s.ask, 5)}</td>
      <td>${fmt(s.spread, 1)}</td><td>${fmt(s.ret_m5, 6)}</td><td>${s.trades ?? 0}</td>`;
    tbody.appendChild(tr);
  });
}

function renderPositions(positions) {
  const tbody = document.getElementById("positions-body");
  const hint = document.getElementById("pos-hint");
  if (!tbody) return;
  if (!positions.length) {
    if (tbody.dataset.keys !== "") {
      tbody.dataset.keys = "";
      tbody.innerHTML = `<tr><td colspan="8" class="dec-empty">ไม่มีไม้เปิด</td></tr>`;
    }
    if (hint) setText("pos-hint", "no open positions");
    return;
  }
  const key = positions.map((p) => p.ticket).join("|");
  let sum = 0;
  positions.forEach((p) => {
    sum += Number(p.profit || 0);
  });
  if (hint) setText("pos-hint", `n=${positions.length} · floating ${fmt(sum, 2)}`);

  if (tbody.dataset.keys === key && tbody.querySelectorAll("tr[data-ticket]").length === positions.length) {
    positions.forEach((p) => {
      const tr = tbody.querySelector(`tr[data-ticket="${p.ticket}"]`);
      if (!tr) return;
      const profit = fmt(p.profit, 2);
      const td = tr.children[5];
      if (td && td.textContent !== profit) {
        td.textContent = profit;
        td.className = Number(p.profit) >= 0 ? "profit-pos" : "profit-neg";
      }
      const open = fmt(p.open_price, 5);
      if (tr.children[4] && tr.children[4].textContent !== open) tr.children[4].textContent = open;
      const lots = fmt(p.lots, 2);
      if (tr.children[3] && tr.children[3].textContent !== lots) tr.children[3].textContent = lots;
    });
    return;
  }

  tbody.dataset.keys = key;
  tbody.innerHTML = "";
  positions.forEach((p) => {
    const cls = Number(p.profit) >= 0 ? "profit-pos" : "profit-neg";
    const tr = document.createElement("tr");
    tr.dataset.ticket = String(p.ticket ?? "");
    tr.innerHTML = `<td>${p.ticket ?? ""}</td>
      <td>${escapeHtml(p.symbol || "")}</td>
      <td>${escapeHtml(p.side || "")}</td>
      <td>${fmt(p.lots, 2)}</td>
      <td>${fmt(p.open_price, 5)}</td>
      <td class="${cls}">${fmt(p.profit, 2)}</td>
      <td>${escapeHtml(p.strategy || p.comment || "")}</td>
      <td><button type="button" class="btn-tiny" data-close-ticket="${p.ticket}" data-close-symbol="${escapeHtml(p.symbol || "")}">Close</button></td>`;
    tbody.appendChild(tr);
  });
  tbody.querySelectorAll("[data-close-ticket]").forEach((btn) => {
    btn.addEventListener("click", () => closePosition(btn.dataset.closeTicket, btn.dataset.closeSymbol));
  });
}

async function closePosition(ticket, symbol) {
  const ask = await Swal.fire({
    ...swalDark,
    icon: "warning",
    title: "ปิดไม้?",
    html: `ticket <b>${escapeHtml(ticket)}</b> · ${escapeHtml(symbol || "")}`,
    showCancelButton: true,
    confirmButtonText: "Close",
    cancelButtonText: "ยกเลิก",
    focusCancel: true,
  });
  if (!ask.isConfirmed) return;
  const url =
    "/api/close?ticket=" +
    encodeURIComponent(ticket || "0") +
    "&symbol=" +
    encodeURIComponent(symbol || "");
  const r = await softJSON(url);
  if (!r.ok) {
    await Swal.fire({ ...swalDark, icon: "error", title: "Close failed", text: r.error });
    return;
  }
  await Swal.fire({
    ...swalDark,
    icon: "success",
    title: "ส่งคำสั่งปิดแล้ว",
    timer: 1800,
    showConfirmButton: false,
  });
  setTimeout(refresh, 2000);
}

let calYear = new Date().getFullYear();
let calMonth = new Date().getMonth() + 1; // 1–12
let calLoading = false;

function signedMoney(v) {
  const n = Number(v) || 0;
  const s = fmt(Math.abs(n), 2);
  if (n > 0) return "+" + s;
  if (n < 0) return "-" + s;
  return s;
}

async function loadProfitCalendar(force) {
  if (calLoading && !force) return;
  calLoading = true;
  const r = await softJSON(
    `/api/calendar?year=${calYear}&month=${calMonth}`
  );
  calLoading = false;
  if (!r.ok) {
    setText("cal-month-label", "ปฏิทินไม่พร้อม");
    return;
  }
  renderIfChanged("calendar", r.data, () => renderProfitCalendar(r.data));
}

function renderProfitCalendar(data) {
  if (!data || !data.ok) return;
  calYear = data.year || calYear;
  calMonth = data.month || calMonth;
  setText("cal-month-label", data.label || `${calMonth}/${calYear}`);
  setText("cal-month-caption", (data.label_en || data.label || "เดือนนี้").toUpperCase());

  const mp = Number(data.month_profit) || 0;
  const mpEl = document.getElementById("cal-month-profit");
  if (mpEl) {
    mpEl.textContent = signedMoney(mp);
    mpEl.className = "cal-stat-big " + (mp > 0 ? "profit-pos" : mp < 0 ? "profit-neg" : "");
  }
  setText(
    "cal-month-meta",
    `${data.profit_days || 0} จาก ${data.active_days || 0} วันที่เทรดกำไร · ${data.month_trades || 0} ไม้`
  );

  const tp = Number(data.today_profit) || 0;
  const todayEl = document.getElementById("cal-today");
  if (todayEl) {
    todayEl.textContent = signedMoney(tp);
    todayEl.className = tp > 0 ? "profit-pos" : tp < 0 ? "profit-neg" : "";
  }
  setText("cal-today-meta", `${data.today_trades || 0} trades`);

  const op = Number(data.open_result) || 0;
  const openEl = document.getElementById("cal-open");
  if (openEl) {
    openEl.textContent = signedMoney(op);
    openEl.className = op > 0 ? "profit-pos" : op < 0 ? "profit-neg" : "";
  }
  setText("cal-open-meta", `${data.open_trades || 0} open`);

  const best = Number(data.best_day) || 0;
  const worst = Number(data.worst_day) || 0;
  setText("cal-best", signedMoney(best));
  setText("cal-worst", signedMoney(worst));

  setText(
    "cal-summary",
    `${signedMoney(mp)} · ${data.profit_days || 0}/${data.active_days || 0} วันกำไร · best ${signedMoney(best)} · worst ${signedMoney(worst)}` +
      (data.scope_th ? ` · ${data.scope_th}` : "")
  );

  const grid = document.getElementById("cal-grid");
  if (!grid) return;
  const headers = data.weekday_headers || ["จ", "อ", "พ", "พฤ", "ศ", "ส", "อา"];
  let html = headers.map((h) => `<div class="cal-head">${escapeHtml(h)}</div>`).join("");
  html += `<div class="cal-head week">สัปดาห์</div>`;

  const cells = data.cells || [];
  const weeks = data.weeks || [];
  let weekIdx = 0;
  let col = 0;
  cells.forEach((c) => {
    if (c.empty) {
      html += `<div class="cal-cell empty"></div>`;
    } else {
      const profit = Number(c.profit) || 0;
      const trades = Number(c.trades) || 0;
      let cls = "cal-cell";
      if (trades > 0) cls += profit >= 0 ? " profit" : " loss";
      if (c.today) cls += " today";
      const amt = trades > 0 ? signedMoney(profit) : "";
      const tr = trades > 0 ? `${trades} trades` : c.today ? "today" : "";
      html += `<div class="${cls}" title="${escapeHtml(c.date || "")}">
        <span class="dow">${c.day}${c.today ? " · วันนี้" : ""}</span>
        <span class="amt">${amt}</span>
        <span class="tr">${tr}</span>
      </div>`;
    }
    col++;
    if (col === 7) {
      const w = weeks[weekIdx] || {};
      const wp = Number(w.profit) || 0;
      const wt = Number(w.trades) || 0;
      const wcls = wt > 0 ? (wp >= 0 ? "profit-pos" : "profit-neg") : "";
      html += `<div class="cal-week">
        <span class="amt ${wcls}">${wt ? signedMoney(wp) : "—"}</span>
        <span class="tr">${wt ? wt + " trades" : "ว่าง"}</span>
      </div>`;
      weekIdx++;
      col = 0;
    }
  });
  grid.innerHTML = html;
}

function shiftCalendar(deltaMonths) {
  calMonth += deltaMonths;
  while (calMonth < 1) {
    calMonth += 12;
    calYear -= 1;
  }
  while (calMonth > 12) {
    calMonth -= 12;
    calYear += 1;
  }
  loadProfitCalendar(true);
}

function pnlBarColors(vals) {
  return (vals || []).map((v) =>
    Number(v) >= 0 ? "rgba(91,214,123,0.75)" : "rgba(255,107,107,0.75)"
  );
}

function renderCharts(data) {
  const hint = document.getElementById("charts-hint");
  if (!data) return;
  const markers = data.markers || [];
  if (!data.ok && data.note) {
    if (hint) hint.textContent = data.note;
  } else if (hint) {
    const zN = (data.zscores || []).length || (data.zscore?.z ? 1 : 0);
    hint.textContent = `history ${data.history_bars || 0} · price ${(data.prices || []).length} · z ${zN} · markers ${markers.length}`;
  }

  const live = data.live_equity || {};
  const liveLabs = live.labels || [];
  const curD = live.current_delta;
  const dlt = live.delta || [];
  const dltLast = dlt.length ? dlt[dlt.length - 1] : curD;
  const dltPos = Number(dltLast) >= 0;
  const deltaHint =
    curD == null
      ? ""
      : Number(curD) >= 0
        ? `ลอยตัว +${fmt(curD, 2)}`
        : `ลอยตัว −${fmt(Math.abs(curD), 2)}`;
  const liveTitle = document.getElementById("chart-live-eq-title");
  if (liveTitle) {
    liveTitle.textContent = deltaHint
      ? `Equity / Balance · ${deltaHint}`
      : "Equity / Balance";
  }
  const liveOpts = chartDefaults();
  liveOpts.scales = {
    ...liveOpts.scales,
    y: {
      ...(liveOpts.scales?.y || {}),
      position: "left",
      title: { display: true, text: "บัญชี", color: chartTheme.tick, font: { size: 10 } },
      ticks: { color: chartTheme.tick, font: { size: 10 } },
      grid: { color: chartTheme.grid },
    },
    y1: {
      position: "right",
      title: { display: true, text: "ลอยตัว", color: chartTheme.tick, font: { size: 10 } },
      ticks: { color: chartTheme.tick, font: { size: 10 } },
      grid: { drawOnChartArea: false },
    },
  };
  liveEqChart = upsertLineChart(liveEqChart, "chart-live-equity", {
    type: "line",
    data: {
      labels: liveLabs,
      datasets: [
        {
          label: "Equity",
          data: live.equity || [],
          borderColor: "#3dd6c6",
          backgroundColor: "transparent",
          borderWidth: 1.8,
          pointRadius: 0,
          tension: 0.15,
          yAxisID: "y",
        },
        {
          label: "Balance",
          data: live.balance || [],
          borderColor: "#8fa3b8",
          borderDash: [5, 4],
          borderWidth: 1.4,
          pointRadius: 0,
          tension: 0.1,
          yAxisID: "y",
        },
        {
          label: "ลอยตัว (E−B)",
          data: dlt,
          borderColor: dltPos ? "#5bd67b" : "#ff6b6b",
          backgroundColor: dltPos ? "rgba(91,214,123,0.12)" : "rgba(255,107,107,0.12)",
          fill: true,
          borderWidth: 1.4,
          pointRadius: 0,
          tension: 0.15,
          yAxisID: "y1",
        },
      ],
    },
    options: liveOpts,
  });

  // index prices to 100 at first bar so EURUSD/USDJPY can share one pane
  const indexed = (data.prices || []).map((s, i) => {
    const closes = s.closes || [];
    const base = closes.find((v) => v > 0) || 1;
    const vals = closes.map((v) => (v / base) * 100);
    return {
      label: s.symbol + " (idx)",
      data: vals,
      borderColor: palette[i % palette.length],
      backgroundColor: "transparent",
      borderWidth: 1.5,
      pointRadius: 0,
      tension: 0.15,
      order: 2,
    };
  });
  const priceLabels =
    (data.prices && data.prices[0] && data.prices[0].labels) ||
    (indexed[0] ? indexed[0].data.map((_, i) => String(i)) : []);
  const n = priceLabels.length;
  const ref = indexed[0]?.data || [];
  const entryDs = {
    label: "entry",
    data: Array.from({ length: n }, (_, i) => {
      const m = markers.find((x) => x.kind === "entry" && x.index === i);
      return m && ref[i] != null ? ref[i] : null;
    }),
    showLine: false,
    pointRadius: 5,
    pointStyle: "triangle",
    backgroundColor: "#5bd67b",
    borderColor: "#5bd67b",
    order: 0,
  };
  const exitDs = {
    label: "exit",
    data: Array.from({ length: n }, (_, i) => {
      const m = markers.find((x) => x.kind === "exit" && x.index === i);
      return m && ref[i] != null ? ref[i] : null;
    }),
    showLine: false,
    pointRadius: 5,
    pointStyle: "rectRot",
    backgroundColor: "#ff6b6b",
    borderColor: "#ff6b6b",
    order: 0,
  };
  const priceDatasets = [...indexed];
  if (n) priceDatasets.push(entryDs, exitDs);

  priceChart = upsertLineChart(priceChart, "chart-price", {
    type: "line",
    data: { labels: priceLabels, datasets: priceDatasets.length ? priceDatasets : [{ label: "no data", data: [] }] },
    options: chartDefaults(),
  });

  const zList =
    data.zscores && data.zscores.length
      ? data.zscores
      : data.zscore
        ? [data.zscore]
        : [];
  const primaryZ = zList[0] || {};
  const zLabels =
    primaryZ.labels && primaryZ.labels.length
      ? primaryZ.labels
      : (primaryZ.z || []).map((_, i) => String(i));
  const zEnter = Number(primaryZ.z_enter || 2);
  const zExit = Number(primaryZ.z_exit || 0.5);
  const zDatasets = zList.map((z, i) => ({
    label: z.pair || "z" + (i + 1),
    data: z.z || [],
    borderColor: palette[i % palette.length],
    borderWidth: i === 0 ? 1.6 : 1.2,
    pointRadius: 0,
    tension: 0.1,
  }));
  if (zLabels.length) {
    zDatasets.push(
      {
        label: "+enter",
        data: zLabels.map(() => zEnter),
        borderColor: "rgba(91,214,123,0.55)",
        borderDash: [4, 4],
        borderWidth: 1,
        pointRadius: 0,
      },
      {
        label: "-enter",
        data: zLabels.map(() => -zEnter),
        borderColor: "rgba(255,107,107,0.55)",
        borderDash: [4, 4],
        borderWidth: 1,
        pointRadius: 0,
      },
      {
        label: "+exit",
        data: zLabels.map(() => zExit),
        borderColor: "rgba(240,180,41,0.45)",
        borderDash: [2, 4],
        borderWidth: 1,
        pointRadius: 0,
      },
      {
        label: "-exit",
        data: zLabels.map(() => -zExit),
        borderColor: "rgba(240,180,41,0.45)",
        borderDash: [2, 4],
        borderWidth: 1,
        pointRadius: 0,
      }
    );
  }
  zChart = upsertLineChart(zChart, "chart-zscore", {
    type: "line",
    data: { labels: zLabels, datasets: zDatasets },
    options: chartDefaults(),
  });

  const eq = Array.isArray(data.equity_curve) ? data.equity_curve.slice() : [];
  const peak = Array.isArray(data.equity_peak) ? data.equity_peak.slice() : [];
  const eqDatasets = [
    {
      label: data.equity_note || "equity",
      data: eq,
      borderColor: "#5bd67b",
      backgroundColor: "rgba(91,214,123,0.12)",
      fill: true,
      borderWidth: 1.5,
      pointRadius: 0,
      tension: 0.2,
    },
  ];
  if (peak.length === eq.length && peak.length > 0) {
    eqDatasets.push({
      label: "จุดสูงสุด (HWM)",
      data: peak,
      borderColor: "rgba(143,163,184,0.7)",
      borderDash: [4, 4],
      borderWidth: 1.2,
      pointRadius: 0,
      fill: false,
      tension: 0,
    });
  }
  equityChart = upsertLineChart(equityChart, "chart-equity", {
    type: "line",
    data: { labels: eq.map((_, i) => String(i)), datasets: eqDatasets },
    options: chartDefaults(),
  });

  const dd = Array.isArray(data.drawdown) ? data.drawdown.slice() : [];
  ddChart = upsertLineChart(ddChart, "chart-drawdown", {
    type: "line",
    data: {
      labels: dd.map((_, i) => String(i)),
      datasets: [
        {
          label: data.drawdown_note || "DD % ของ balance",
          data: dd,
          borderColor: "#ff6b6b",
          backgroundColor: "rgba(255,107,107,0.18)",
          fill: true,
          borderWidth: 1.5,
          pointRadius: 0,
          tension: 0.15,
        },
      ],
    },
    options: (() => {
      const opt = chartDefaults();
      opt.scales = opt.scales || {};
      opt.scales.y = {
        ...(opt.scales.y || {}),
        ticks: {
          ...((opt.scales.y && opt.scales.y.ticks) || {}),
          callback: (v) => v + "%",
        },
      };
      opt.plugins = opt.plugins || {};
      opt.plugins.tooltip = {
        ...(opt.plugins.tooltip || {}),
        callbacks: {
          label: (ctx) => {
            const y = ctx.parsed?.y;
            return (ctx.dataset?.label || "DD") + ": " + (y != null ? Number(y).toFixed(2) + "%" : "—");
          },
        },
      };
      return opt;
    })(),
  });

  const daily = data.daily_pnl || {};
  dailyChart = upsertLineChart(dailyChart, "chart-daily", {
    type: "bar",
    data: {
      labels: daily.labels || [],
      datasets: [
        {
          label: daily.note || "daily",
          data: daily.values || [],
          backgroundColor: pnlBarColors(daily.values),
          borderWidth: 0,
        },
      ],
    },
    options: chartDefaults(),
  });

  const strat = data.strategy_pnl || {};
  stratChart = upsertLineChart(stratChart, "chart-strategy", {
    type: "bar",
    data: {
      labels: strat.labels || [],
      datasets: [
        {
          label: strat.note || "strategy",
          data: strat.values || [],
          backgroundColor: pnlBarColors(strat.values),
          borderWidth: 0,
        },
      ],
    },
    options: chartDefaults(),
  });

  const sess = data.session_pnl || {};
  sessionChart = upsertLineChart(sessionChart, "chart-session", {
    type: "bar",
    data: {
      labels: sess.labels || [],
      datasets: [
        {
          label: sess.note || "session",
          data: sess.values || [],
          backgroundColor: pnlBarColors(sess.values),
          borderWidth: 0,
        },
      ],
    },
    options: chartDefaults(),
  });

  const holds = data.hold_scatter || [];
  const winPts = [];
  const lossPts = [];
  holds.forEach((p) => {
    const pt = {
      x: Number(p.hold_min) || 0,
      y: Number(p.profit) || 0,
      ticket: p.ticket,
      symbol: p.symbol,
      strategy: p.strategy,
    };
    if (p.win || pt.y > 0) winPts.push(pt);
    else lossPts.push(pt);
  });
  const holdOpts = chartDefaults();
  holdOpts.plugins = {
    ...holdOpts.plugins,
    tooltip: {
      callbacks: {
        label(ctx) {
          const raw = ctx.raw || {};
          return `${raw.symbol || ""} · ${fmtHold(raw.x)} · ${fmt(raw.y, 2)} · ${raw.strategy || ""} #${raw.ticket || ""}`;
        },
      },
    },
  };
  holdOpts.scales = {
    x: {
      type: "linear",
      title: { display: true, text: "ถือ (นาที)", color: chartTheme.tick, font: { size: 10 } },
      ticks: {
        color: chartTheme.tick,
        font: { size: 10 },
        callback(v) {
          return fmtHold(v);
        },
      },
      grid: { color: chartTheme.grid },
    },
    y: {
      title: { display: true, text: "กำไร / ขาดทุน", color: chartTheme.tick, font: { size: 10 } },
      ticks: { color: chartTheme.tick, font: { size: 10 } },
      grid: { color: chartTheme.grid },
    },
  };
  holdChart = upsertLineChart(holdChart, "chart-hold", {
    type: "scatter",
    data: {
      datasets: [
        {
          label: "ได้กำไร",
          data: winPts,
          backgroundColor: "rgba(91,214,123,0.85)",
          borderColor: "#5bd67b",
          pointStyle: "rectRot",
          pointRadius: 5,
          pointHoverRadius: 7,
        },
        {
          label: "ขาดทุน",
          data: lossPts,
          backgroundColor: "rgba(255,107,107,0.85)",
          borderColor: "#ff6b6b",
          pointStyle: "circle",
          pointRadius: 5,
          pointHoverRadius: 7,
        },
      ],
    },
    options: holdOpts,
  });
}

document.getElementById("btn-journal")?.addEventListener("click", () => loadJournal());

function renderCorr(matrix) {
  renderCorrInto("corr", matrix);
}

function renderCorrInto(elId, matrix) {
  const root = document.getElementById(elId);
  if (!root) return;
  const syms = Object.keys(matrix || {}).sort();
  if (!syms.length) {
    root.textContent = "รอข้อมูล correlation (สะสมทีละแท่ง M5)…";
    root.style.gridTemplateColumns = "";
    return;
  }
  root.innerHTML = "";
  root.style.gridTemplateColumns = `80px repeat(${syms.length}, minmax(64px, 1fr))`;

  const head = document.createElement("div");
  head.className = "corr-cell corr-head";
  head.textContent = "";
  root.appendChild(head);
  syms.forEach((s) => {
    const c = document.createElement("div");
    c.className = "corr-cell corr-head";
    c.textContent = s;
    root.appendChild(c);
  });

  syms.forEach((a) => {
    const label = document.createElement("div");
    label.className = "corr-cell corr-head";
    label.textContent = a;
    root.appendChild(label);
    syms.forEach((b) => {
      let v = matrix[a]?.[b] ?? 0;
      if (Number.isNaN(v) || !Number.isFinite(v)) v = 0;
      const cell = document.createElement("div");
      cell.className = "corr-cell";
      cell.textContent = v.toFixed(2);
      const intensity = Math.min(1, Math.abs(v));
      const hue = v >= 0 ? 160 : 0;
      cell.style.background = `hsla(${hue}, 60%, ${20 + intensity * 25}%, 0.9)`;
      root.appendChild(cell);
    });
  });
}

const swalDark = {
  customClass: { popup: "joker-swal" },
  background: "#171e26",
  color: "#e7eef7",
  confirmButtonColor: "#3dd6c6",
  cancelButtonColor: "#2a3542",
};

document.getElementById("btn-ping")?.addEventListener("click", async () => {
  setHealth("pinging EA…", "");
  const r = await softJSON("/api/ping-ea");
  if (!r.ok) {
    setHealth("ping failed: " + r.error, "bad");
    await Swal.fire({
      ...swalDark,
      icon: "error",
      title: "Ping ไม่สำเร็จ",
      text: r.error,
    });
    return;
  }
  const seq = r.data.signal?.seq ?? "?";
  setHealth("ping sent seq=" + seq + " — wait pong", "ok");
  await Swal.fire({
    ...swalDark,
    icon: "info",
    title: "Ping ส่งแล้ว",
    html: `seq=<b>${seq}</b><br>รอ EA ตอบ <code>pong</code> ใน ~2–5 วินาที`,
    timer: 2500,
    showConfirmButton: false,
  });
  setTimeout(refresh, 2500);
});

document.getElementById("btn-test-buy")?.addEventListener("click", async () => {
  const eaState = (document.getElementById("ea-state")?.textContent || "").toLowerCase();
  const healthTxt = (document.getElementById("health")?.textContent || "").toLowerCase();
  if (eaState.includes("halt") || healthTxt.includes("halt")) {
    await Swal.fire({
      ...swalDark,
      icon: "info",
      title: "EA อยู่ใน Daily Halt",
      text: "ตอนนี้ EA ไม่รับไม้ใหม่ — รอพ้นวันหรือปลด halt ที่ฝั่ง MT4 ก่อน",
    });
    return;
  }
  const sym = (document.querySelector("#market-body tr td")?.textContent || "EURUSDm").trim();
  const ask = await Swal.fire({
    ...swalDark,
    icon: "warning",
    title: "ยืนยัน Test Buy?",
    html: `จะส่งคำสั่ง <b>BUY</b> จริง (min lot) ไปที่ <b>${escapeHtml(sym)}</b><br><br>ควรใช้บัญชี <b>DEMO</b> เท่านั้น`,
    showCancelButton: true,
    confirmButtonText: "ส่งคำสั่งซื้อ",
    cancelButtonText: "ยกเลิก",
    reverseButtons: true,
    focusCancel: true,
  });
  if (!ask.isConfirmed) return;

  setHealth("sending TEST BUY…", "");
  Swal.fire({
    ...swalDark,
    title: "กำลังส่งคำสั่ง…",
    allowOutsideClick: false,
    didOpen: () => Swal.showLoading(),
  });

  const r = await softJSON("/api/test-trade?confirm=1&side=buy&symbol=" + encodeURIComponent(sym));
  if (!r.ok) {
    setHealth("test-trade failed: " + r.error, "bad");
    await Swal.fire({
      ...swalDark,
      icon: "error",
      title: "ส่งคำสั่งไม่สำเร็จ",
      text: r.error,
    });
    return;
  }

  const used = r.data.signal?.symbol || sym;
  setHealth("TEST BUY sent " + used + " — wait Trade tab", "ok");
  await Swal.fire({
    ...swalDark,
    icon: "success",
    title: "ส่งคำสั่ง BUY แล้ว",
    html: `สัญลักษณ์ <b>${escapeHtml(used)}</b><br>ดูแท็บ Trade ใน MT4 ว่ามีออเดอร์หรือยัง`,
    confirmButtonText: "ตกลง",
  });
  setTimeout(refresh, 3000);
  setTimeout(refresh, 6000);
});

document.getElementById("btn-settings-preset-fast")?.addEventListener("click", () => {
  fillSettingsForm({
    z_enter: 1.3,
    min_arb_bps: 1.2,
    min_ml_confidence: 0.42,
    news_window_min: 12,
    corr_lookback: 30,
    corr_baseline: 0.8,
    corr_break_delta: 0.15,
    allow_trade: true,
    z_exit: 0.7,
    arb_exit_bps: 1.5,
    exit_min_profit: 0,
    basket_max_loss: 20,
    max_entry_spread_pts: 50,
    entry_cost_buffer_bps: 1.0,
    paper_mode: false,
    max_hold_minutes: 90,
    eval_ms: 1500,
    entry_cooldown_sec: 90,
    stale_market_sec: 20,
    ea_max_spread_points: 50,
    ea_risk_percent: 0.5,
    ea_max_daily_loss_pct: 2,
    ea_max_heat_pct: 5,
    ea_allow_basket: true,
    ea_allow_test_trade: true,
    alert_drawdown_pct: 2.0,
    alert_eod_hour_local: 22,
  });
});

document.getElementById("btn-settings-preset-safe")?.addEventListener("click", () => {
  fillSettingsForm({
    z_enter: 2.0,
    min_arb_bps: 3.0,
    min_ml_confidence: 0.55,
    news_window_min: 30,
    corr_lookback: 40,
    corr_baseline: 0.85,
    corr_break_delta: 0.2,
    allow_trade: true,
    z_exit: 0.5,
    arb_exit_bps: 1.0,
    exit_min_profit: 0,
    basket_max_loss: 25,
    max_entry_spread_pts: 40,
    entry_cost_buffer_bps: 1.5,
    paper_mode: true,
    max_hold_minutes: 240,
    eval_ms: 2000,
    entry_cooldown_sec: 180,
    stale_market_sec: 30,
    ea_max_spread_points: 40,
    ea_risk_percent: 0.5,
    ea_max_daily_loss_pct: 2,
    ea_max_heat_pct: 5,
    ea_allow_basket: true,
    ea_allow_test_trade: true,
    alert_drawdown_pct: 2.0,
    alert_eod_hour_local: 22,
  });
});

document.getElementById("btn-flatten")?.addEventListener("click", async () => {
  const ask = await Swal.fire({
    ...swalDark,
    icon: "warning",
    title: "Flatten ทั้งหมด?",
    text: "จะปิดทุกไม้ magic ของ EA",
    showCancelButton: true,
    confirmButtonText: "Flatten",
    cancelButtonText: "ยกเลิก",
    focusCancel: true,
  });
  if (!ask.isConfirmed) return;
  const r = await softJSON("/api/flatten?confirm=1");
  if (!r.ok) {
    await Swal.fire({ ...swalDark, icon: "error", title: "Flatten failed", text: r.error });
    return;
  }
  await Swal.fire({
    ...swalDark,
    icon: "success",
    title: "ส่ง Flatten แล้ว",
    timer: 1800,
    showConfirmButton: false,
  });
  setTimeout(refresh, 2500);
});

document.getElementById("settings-form")?.addEventListener("submit", async (ev) => {
  ev.preventDefault();
  // merge over current settings so missing/new fields are not wiped to false/0
  const cur = await softJSON("/api/settings");
  const form = readSettingsForm();
  const body = cur.ok && cur.data ? { ...cur.data, ...form } : form;
  Swal.fire({ ...swalDark, title: "Saving…", didOpen: () => Swal.showLoading(), allowOutsideClick: false });
  const r = await postJSON("/api/settings", body);
  if (!r.ok) {
    await Swal.fire({ ...swalDark, icon: "error", title: "บันทึกไม่สำเร็จ", text: r.error });
    return;
  }
  fillSettingsForm(r.data.settings || body);
  await Swal.fire({
    ...swalDark,
    icon: "success",
    title: "บันทึกแล้ว",
    text: "จุดเดียวแล้ว — Brain+EA ใช้ค่านี้ (ทับ Inputs MT4)",
    timer: 2200,
    showConfirmButton: false,
  });
});

document.getElementById("btn-news")?.addEventListener("click", async () => {
  Swal.fire({ ...swalDark, title: "Reloading news…", didOpen: () => Swal.showLoading(), allowOutsideClick: false });
  const r = await softJSON("/api/news/reload");
  if (!r.ok) {
    await Swal.fire({ ...swalDark, icon: "error", title: "News reload failed", text: r.error });
    return;
  }
  await Swal.fire({
    ...swalDark,
    icon: "success",
    title: "News updated",
    text: `mode=${r.data.mode || "ok"} total=${r.data.total ?? "?"}`,
  });
  refresh();
});

document.getElementById("btn-glossary")?.addEventListener("click", () => openGlossaryPopup());

document.getElementById("btn-train")?.addEventListener("click", async () => {
  const start = await softJSON("/api/ml/train");
  if (!start.ok) {
    await Swal.fire({ ...swalDark, icon: "warning", title: "Train incomplete", text: start.error });
    return;
  }
  if (start.data?.error && !start.data?.started && !start.data?.already_running) {
    await Swal.fire({ ...swalDark, icon: "warning", title: "Train incomplete", text: start.data.error });
    return;
  }
  const d = await pollJobUntilDone("/api/ml/train?status=1", "ML train (parallel families)");
  const res = d?.result || {};
  const wf = res.walk_forward || {};
  const by = wf.by_family || {};
  const famHtml = Object.keys(by)
    .map((k) => {
      const f = by[k] || {};
      return `${k}: hit=${fmt((f.hit_rate || 0) * 100, 1)}% n=${f.test_n ?? 0}`;
    })
    .join("<br>");
  await Swal.fire({
    ...swalDark,
    icon: d?.error || res.ok === false ? "warning" : "success",
    title: "ML walk-forward",
    html: `updates=${res.updates ?? "—"}<br>hit=${fmt((wf.hit_rate || 0) * 100, 1)}% test_n=${wf.test_n ?? "—"} folds=${wf.folds ?? "—"}<br>${famHtml || "<span class='hint'>per-family</span>"}`,
  });
  refresh();
});

document.getElementById("btn-learn-journal")?.addEventListener("click", async () => {
  Swal.fire({ ...swalDark, title: "Learning from journal…", didOpen: () => Swal.showLoading(), allowOutsideClick: false });
  const r = await softJSON("/api/ml/learn-journal?limit=500");
  if (!r.ok) {
    await Swal.fire({ ...swalDark, icon: "warning", title: "Learn journal failed", text: r.error });
    return;
  }
  const by = r.data.by_family || {};
  const famParts = Object.keys(by).map((k) => `${k}=${by[k]}`).join(" · ") || "—";
  await Swal.fire({
    ...swalDark,
    icon: "success",
    title: "Journal → ML",
    html: `updated=${r.data.updated ?? 0} · skipped=${r.data.skipped ?? 0} / scanned=${r.data.scanned ?? 0}<br>${escapeHtml(famParts)}<br><span class="hint">รอบปกติ Brain เรียนไมใหม่เองทุก ~10 นาที</span>`,
  });
  refresh();
});

document.getElementById("btn-cal-prev")?.addEventListener("click", () => shiftCalendar(-1));
document.getElementById("btn-cal-next")?.addEventListener("click", () => shiftCalendar(1));
document.getElementById("btn-cal-today")?.addEventListener("click", () => {
  const n = new Date();
  calYear = n.getFullYear();
  calMonth = n.getMonth() + 1;
  loadProfitCalendar(true);
});

document.getElementById("btn-backtest")?.addEventListener("click", async () => {
  const start = await softJSON("/api/backtest?run=1");
  if (!start.ok) {
    await Swal.fire({ ...swalDark, icon: "error", title: "Backtest failed", text: start.error });
    return;
  }
  const d = await pollJobUntilDone("/api/backtest?status=1", "Backtest (parallel pairs)");
  const b = d?.result?.report || d?.result || {};
  await Swal.fire({
    ...swalDark,
    icon: d?.error || b.ok === false ? "info" : "success",
    title: "Backtest result",
    html: b.ok
      ? `<b>${escapeHtml(b.pair || "")}</b><br>trades=${b.trades} WR=${fmt(b.win_rate_pct, 1)}%<br>net=${fmt(b.net_score, 5)} maxDD=${fmt(b.max_dd, 5)}`
      : escapeHtml(b.note || d?.error || d?.message || "no data"),
  });
  refresh();
});

const hashTab = (location.hash || "").replace(/^#/, "");
const validTabs = ["overview", "ml", "charts", "market", "journal", "lab", "forecast", "settings", "pairs", "lab-pairs", "lab-console", "lab-indicator"];
switchTab(validTabs.includes(hashTab) ? hashTab : "overview");
refresh();
setInterval(refresh, 2000);
