import styleSpec from "./style.json" with { type: "json" }

export interface Quota {
  label?: string
  used5: number
  used7: number
  reset5Ms?: number
  reset7Ms?: number
}

export interface RenderFields {
  dir?: string
  model?: string
  version?: string
  session?: string
  worktree?: string
  inTokens?: number
  outTokens?: number
  cacheRead?: number
  cacheCreate?: number
  ctxSize?: number
  ctxUsed?: number | null
  usedPct?: number | null
  costUSD?: number
  speedTPS?: number
  durMS?: number
  effort?: string
  think?: string
  style?: string
  fast?: boolean
  sandbox?: boolean
  planTier?: string
  email?: string
  channelUsage?: string
  quotas?: Quota[]
  mcpEnabled?: number
}

export interface RenderGit {
  branch?: string
  dirty?: number
  ahead?: number
  behind?: number
  add?: number
  del?: number
  worktree?: string
}

export interface RenderBilling {
  label?: string
  text?: string
  stale?: boolean
  account?: string
  expiring?: string
}

export interface RenderLayout {
  width: number
  container: number
  line1Left: string
  line1Right: string
  line2: string
  usedPct: number
}

export interface RenderOptions {
  homeDir?: string
  haikitAccount?: string
  haikitAccountMultiplier?: string
  // There is deliberately no "where does the speed go" option: the rate is
  // drawn on line 2 in front of the model for every client, and line 1 never
  // carries it. See internal/render/bar.go in the Go tree.
}

const GLYPHS = new Set([
  "█", "░", "▲", "▼", "↑", "↓",
  "↻", "…", "·", "⚡", "💾", "🔒", "×",
  "📨", "⬤",
])

const EFFORT_WORDS = new Set<string>(styleSpec.effort_words)
const PLAN_NAMES: Record<string, string> = styleSpec.plan_names
const TRIAL_SUFFIX: string = styleSpec.trial_suffix || "T"

export function segWidth(s: string): number {
  let w = 0
  for (const ch of s) {
    const cp = ch.codePointAt(0) ?? 0
    if (cp >= 0x20 && cp <= 0x7e) {
      w += 1
    } else if (GLYPHS.has(ch)) {
      w += 1
    } else {
      w += 2
    }
  }
  return w
}

function runeWidth(ch: string): number {
  const cp = ch.codePointAt(0) ?? 0
  if ((cp >= 0x20 && cp <= 0x7e) || GLYPHS.has(ch)) return 1
  return 2
}

export function truncHead(s: string, max: number): string {
  if (max <= 0) return ""
  if (segWidth(s) <= max) return s
  if (max === 1) return "…"
  const budget = max - 1
  let acc = 0
  let out = ""
  for (const ch of s) {
    const w = runeWidth(ch)
    if (acc + w > budget) break
    acc += w
    out += ch
  }
  return out + "…"
}

export function truncTail(s: string, max: number): string {
  if (max <= 0) return ""
  if (segWidth(s) <= max) return s
  if (max === 1) return "…"
  const budget = max - 1
  const runes = [...s]
  let acc = 0
  let cut = runes.length
  for (let i = runes.length - 1; i >= 0; i--) {
    const w = runeWidth(runes[i])
    if (acc + w > budget) break
    acc += w
    cut = i
  }
  return "…" + runes.slice(cut).join("")
}

export function normalizePath(p: string): string {
  let s = p.replaceAll("\\", "/")
  while (s.includes("//")) s = s.replaceAll("//", "/")
  return s
}

export function displayPath(dir: string, home: string): string {
  const d = normalizePath(dir)
  const h = normalizePath(home)
  if (!d || !h) return d
  const hasBoundary = (a: string, b: string) => a.length === b.length || b.endsWith("/") || a[b.length] === "/"
  if (d.startsWith(h) && hasBoundary(d, h)) return "~" + d.slice(h.length)
  if (
    d.length > 2 &&
    h.length > 2 &&
    d.slice(0, 2).toLowerCase() === h.slice(0, 2).toLowerCase() &&
    d.length >= h.length &&
    d.slice(2, h.length) === h.slice(2) &&
    hasBoundary(d, h)
  ) {
    return "~" + d.slice(h.length)
  }
  return d
}

export function baseName(p: string): string {
  let s = normalizePath(p)
  while (s.endsWith("/") && s.length > 1) s = s.slice(0, -1)
  if (!s) return ""
  const idx = s.lastIndexOf("/")
  return idx >= 0 ? s.slice(idx + 1) : s
}

export function oneLine(s: string): string {
  let out = ""
  let space = true
  for (const ch of s) {
    const cp = ch.codePointAt(0) ?? 0
    const isCtrl = cp < 0x20 || (cp >= 0x7f && cp <= 0x9f) || cp === 0x2028 || cp === 0x2029
    const mapped = isCtrl ? " " : ch
    if (mapped === " ") {
      if (space) continue
      space = true
    } else {
      space = false
    }
    out += mapped
  }
  return out.trim()
}

export function fmtTokens(n: number): string {
  const v = Number.isFinite(n) && n > 0 ? Math.trunc(n) : 0
  if (v >= 1_000_000) {
    return `${Math.trunc(v / 1_000_000)}.${Math.trunc((v % 1_000_000) / 100_000)}M`
  }
  return `${Math.trunc(v / 1_000)}.${Math.trunc((v % 1_000) / 100)}K`
}

export function fmtDuration(ms: number): string {
  const ds = Math.trunc((ms || 0) / 1000)
  const h = Math.trunc(ds / 3600)
  const m = Math.trunc((ds % 3600) / 60)
  const s = ds % 60
  if (h > 0) return `${h}h${m}m`
  return `${m}m${s}s`
}

export function calcUsed(remaining: number | undefined | null): number {
  if (typeof remaining !== "number" || Number.isNaN(remaining) || remaining < 0) return -1
  if (remaining >= 1) return 0
  if (remaining <= 0) return 100
  const s = remaining.toFixed(6)
  if (s === "1.000000") return 1
  if (s.length < 4 || s[0] !== "0" || s[1] !== ".") return -1
  const n = Number.parseInt(s.slice(2, 4), 10)
  if (Number.isNaN(n)) return -1
  return 100 - n
}

function isMultiplier(s: string): boolean {
  if (s.length < 2 || !s.endsWith("x")) return false
  for (let i = 0; i < s.length - 1; i++) {
    const c = s.charCodeAt(i)
    if (c < 48 || c > 57) return false
  }
  return true
}

function trailingMultiplierIndex(s: string): number {
  if (s.length < 3 || (s[s.length - 1] !== "x" && s[s.length - 1] !== "X")) return -1
  let i = s.length - 2
  let seenDot = false
  let seenDigit = false
  while (i >= 0) {
    const ch = s[i]
    if (ch >= "0" && ch <= "9") {
      seenDigit = true
      i--
      continue
    }
    if (ch === "." && !seenDot && seenDigit) {
      seenDot = true
      i--
      continue
    }
    break
  }
  if (!seenDigit || i < 0 || s[i + 1] === ".") return -1
  return i + 1
}

function appendTrial(plan: string): string {
  const idx = plan.indexOf(" ")
  if (idx >= 0) {
    const head = plan.slice(0, idx)
    const tail = plan.slice(idx + 1)
    if (isMultiplier(tail)) return `${head}${TRIAL_SUFFIX}${tail}`
  }
  const mIdx = trailingMultiplierIndex(plan)
  if (mIdx > 0) return `${plan.slice(0, mIdx)}${TRIAL_SUFFIX}${plan.slice(mIdx)}`
  return `${plan}${TRIAL_SUFFIX}`
}

export function planName(tier: string): string {
  if (!tier) return ""
  const sepIdx = tier.indexOf("·")
  if (sepIdx >= 0) {
    const b = PLAN_NAMES[tier.slice(0, sepIdx).trim()] ?? tier.slice(0, sepIdx).trim()
    const r = tier.slice(sepIdx + 1).trim()
    if (!r) return b
    if (r.toLowerCase() === "trial") return appendTrial(b)
    if (!b) return r
    return `${b}·${r}`
  }
  return PLAN_NAMES[tier] ?? tier
}

function parenWords(model: string): string[] {
  const out: string[] = []
  for (let i = 0; i < model.length; i++) {
    if (model[i] !== "(") continue
    const j = model.indexOf(")", i)
    if (j < 0) break
    out.push(model.slice(i + 1, j).trim().toLowerCase())
    i = j
  }
  return out
}

function normalizeFields(f: RenderFields): RenderFields {
  const out: RenderFields = { ...f }
  let effort = (out.effort ?? "").trim().toLowerCase()
  let think = (out.think ?? "").trim().toLowerCase()
  const model = out.model ?? ""

  if (!effort) {
    for (const w of parenWords(model)) {
      if (EFFORT_WORDS.has(w)) {
        effort = w
        break
      }
    }
  }
  if (!think) {
    for (const w of parenWords(model)) {
      if (w === "no-think" || w === "no-thinking" || w === "nothink") {
        think = "no-think"
        break
      }
      if (w === "think" || w === "thinking") {
        think = "think"
        break
      }
    }
  }
  if (think === "nothink") think = "no-think"
  if (think === "no-think") effort = ""
  out.effort = effort
  out.think = think
  return out
}

function cleanModel(model: string, effort: string): string {
  let s = model
  while (true) {
    const i = s.indexOf("[")
    if (i < 0) break
    const j = s.indexOf("]", i)
    if (j < 0) break
    const inner = s.slice(i + 1, j)
    if (inner && /[0-9]/.test(inner) && /[mMkK]$/.test(inner)) {
      s = s.slice(0, i) + s.slice(j + 1)
      continue
    }
    break
  }
  const removable = (w: string) =>
    EFFORT_WORDS.has(w) ||
    w === "thinking" ||
    w === "think" ||
    w === "no-think" ||
    w === "no-thinking" ||
    w === "nothink" ||
    (effort !== "" && w === effort)

  while (s.endsWith(")")) {
    const i = s.lastIndexOf("(")
    if (i < 0) break
    const w = s.slice(i + 1, -1).trim().toLowerCase()
    if (!removable(w)) break
    s = s.slice(0, i).trim()
  }
  while (true) {
    const i = s.indexOf("(")
    if (i < 0) break
    const j = s.indexOf(")", i)
    if (j < 0) break
    const w = s.slice(i + 1, j).trim().toLowerCase()
    if (
      !EFFORT_WORDS.has(w) &&
      w !== "thinking" &&
      w !== "think" &&
      w !== "no-think" &&
      w !== "no-thinking" &&
      w !== "nothink"
    ) {
      break
    }
    s = (s.slice(0, i) + s.slice(j + 1)).trim()
  }
  while (s.includes("  ")) s = s.replaceAll("  ", " ")
  return s.trim()
}

export function modelSeg(f: RenderFields): string {
  const raw = f.model ?? ""
  const name = cleanModel(raw, f.effort ?? "") || raw
  let seg = name
  if ((f.ctxSize ?? 0) > 0) {
    seg += " " + fmtTokens(f.ctxSize!)
  }
  const flags: string[] = []
  if (f.effort) flags.push(f.effort)
  if (f.fast) flags.push("fast")
  if (f.think === "think") flags.push("think")
  if (f.think === "no-think") flags.push("no-think")
  if (f.sandbox) flags.push("🔒sandbox")
  if (f.style && f.style !== "default") flags.push(`[${f.style}]`)
  if (flags.length > 0) seg += " " + flags.join(" ")
  return oneLine(seg)
}

const MAX_SAFE_PCT = 1_000_000

function nonNegInt(n: number | undefined | null): number {
  return typeof n === "number" && Number.isFinite(n) && n > 0 ? Math.trunc(n) : 0
}

function contextSegWithPct(f: RenderFields): [string, number] {
  const ctx = nonNegInt(f.ctxSize)
  const hasCtxUsed = typeof f.ctxUsed === "number" && Number.isFinite(f.ctxUsed) && f.ctxUsed >= 0
  if (typeof f.usedPct === "number" && Number.isFinite(f.usedPct) && f.usedPct >= 0) {
    const pctVal = Math.min(f.usedPct, MAX_SAFE_PCT)
    if (hasCtxUsed) {
      const pct = Math.round(pctVal)
      return [`${fmtTokens(Math.trunc(f.ctxUsed!))}(${pct}%)`, pct]
    }
    if (ctx <= 0) {
      if (pctVal === 0) return ["0.0K(0%)", 0]
      const pct = Math.round(pctVal)
      return [`${pct}%`, pct]
    }
    const hundredths = Math.trunc(pctVal * 100 + 0.5)
    const pct = Math.trunc((hundredths + 50) / 100)
    const used = Math.trunc((hundredths * ctx + 5000) / 10000)
    return [`${fmtTokens(used)}(${pct}%)`, pct]
  }
  const used = hasCtxUsed
    ? Math.trunc(f.ctxUsed!)
    : nonNegInt(f.inTokens) + nonNegInt(f.outTokens)
  if (ctx <= 0) {
    if (used === 0) return ["0.0K(0%)", 0]
    return [fmtTokens(used), 0]
  }
  const pct = Math.trunc((used * 100 + Math.trunc(ctx / 2)) / ctx)
  return [`${fmtTokens(used)}(${pct}%)`, pct]
}

function perfSegAt(f: RenderFields, lvl: number): string {
  const parts = [`In:${fmtTokens(f.inTokens ?? 0)} Out:${fmtTokens(f.outTokens ?? 0)}`]
  if (lvl <= 5 && (f.cacheRead ?? 0) > 0) {
    parts[0] += ` Cache:${fmtTokens(f.cacheRead!)}`
  }
  if (lvl <= 4 && (f.cacheCreate ?? 0) > 0) {
    parts[0] += ` CacheWrite:${fmtTokens(f.cacheCreate!)}`
  }
  if (lvl <= 3 && typeof f.costUSD === "number" && Number.isFinite(f.costUSD) && f.costUSD > 0) {
    const cn = f.costUSD.toFixed(2)
    if (cn !== "0.00") parts.push(`$${cn}`)
  }
  if (lvl <= 1 && typeof f.durMS === "number" && Number.isFinite(f.durMS) && f.durMS > 0) {
    parts.push(fmtDuration(f.durMS))
  }
  return parts.join(" ")
}

function perfTailSeg(f: RenderFields, lvl: number): string {
  const tps = f.speedTPS ?? 0
  if (lvl > 2 || !Number.isFinite(tps) || tps < 0.05) return ""
  return `${tps.toFixed(1)}t/s`
}

function perfTiers(f: RenderFields): string[] {
  const out: string[] = []
  for (let lvl = 0; lvl <= 6; lvl++) {
    const s = perfSegAt(f, lvl)
    if (out.length > 0 && out[out.length - 1] === s) continue
    out.push(s)
  }
  return out
}

function lineSeg(g: RenderGit): string {
  const add = g.add ?? 0
  const del = g.del ?? 0
  if (add !== 0 && del !== 0) return `+${add}/-${del}`
  if (add !== 0) return `+${add}`
  if (del !== 0) return `-${del}`
  return ""
}

function gitSegment(g: RenderGit, worktree: string): string {
  const branch = oneLine(g.branch ?? "")
  const wt = oneLine(worktree)
  let seg = ""
  const ls = lineSeg(g)
  if (branch) {
    seg = " " + branch
    const items: string[] = []
    if ((g.dirty ?? 0) > 0) items.push(`*${g.dirty}`)
    const ahead = g.ahead ?? 0
    const behind = g.behind ?? 0
    if (ahead > 0 && behind > 0) items.push(`^${ahead}v${behind}`)
    else if (ahead > 0) items.push(`^${ahead}`)
    else if (behind > 0) items.push(`v${behind}`)
    if (ls) items.push(ls)
    if (items.length > 0) seg += " " + items.join("/")
  } else if (ls) {
    seg = " " + ls
  }
  if (wt) seg += ` wt:${wt}`
  return seg
}

function pad2(n: number): string {
  return String(n).padStart(2, "0")
}

function formatLocalHHMM(ms: number): string {
  if (!Number.isFinite(ms) || Math.abs(ms) > 8.64e15) return ""
  const d = new Date(ms)
  if (Number.isNaN(d.getTime())) return ""
  return `${pad2(d.getHours())}:${pad2(d.getMinutes())}`
}

function formatLocalDDHHMM(ms: number): string {
  if (!Number.isFinite(ms) || Math.abs(ms) > 8.64e15) return ""
  const d = new Date(ms)
  if (Number.isNaN(d.getTime())) return ""
  return `${pad2(d.getDate())} ${pad2(d.getHours())}:${pad2(d.getMinutes())}`
}

function quotaSeg(quotas: Quota[] | undefined, lvl: number): string {
  if (!quotas || quotas.length === 0) return ""
  const segs: string[] = []
  for (const q of quotas) {
    let p5 = ""
    let p7 = ""
    if (q.used5 >= 0) {
      p5 = `${q.used5}%`
      if (lvl <= 2 && q.reset5Ms && q.reset5Ms > 0) {
        const ts = formatLocalHHMM(q.reset5Ms)
        if (ts) p5 += `(${ts})`
      }
    }
    if (q.used7 >= 0 && lvl <= 3) {
      p7 = `${q.used7}%`
      if (lvl <= 2 && q.reset7Ms && q.reset7Ms > 0) {
        const ts = formatLocalDDHHMM(q.reset7Ms)
        if (ts) p7 += `(${ts})`
      }
    }
    let seg = p5
    if (p5 && p7) seg = `${p5}/${p7}`
    else if (p7) seg = p7
    if (seg && q.label) seg = `${q.label}·${seg}`
    if (seg) segs.push(seg)
  }
  return segs.join(" | ")
}

function billingSeg(b: RenderBilling, lvl: number): string {
  if (!b.text || lvl > 3) return ""
  if (b.account) {
    const total = b.stale ? `${b.text}?` : b.text
    if (lvl <= 1 && b.expiring) return `${b.account} (${total} | ${b.expiring} in 24h)`
    if (lvl <= 2) return `${b.account} (${total})`
    return total
  }
  let seg = b.stale ? `${b.text}?` : b.text
  if (lvl === 0 && b.label) seg = `${b.label} ${seg}`
  return seg
}

function rawAccountText(f: RenderFields, haikitAccount?: string): string {
  return oneLine(haikitAccount || f.email || "")
}

function formatMultiplierTag(w: unknown): string {
  if (typeof w !== "number" || !Number.isFinite(w) || w <= 0) return ""
  const rounded = Math.round(w)
  if (Math.abs(w - rounded) < 1e-9) return `${rounded}x`
  const val = Math.round(w * 10000) / 10000
  return `${val}x`
}

function parseAccountMultiplier(raw: string): { value: number; email: string } | null {
  if (raw.startsWith("{")) {
    try {
      const parsed = JSON.parse(raw) as { email?: unknown; multiplier?: unknown }
      if (!parsed || typeof parsed !== "object") return null
      if (typeof parsed.multiplier !== "number" || !Number.isFinite(parsed.multiplier) || parsed.multiplier <= 0) {
        return null
      }
      return {
        value: parsed.multiplier,
        email: typeof parsed.email === "string" ? oneLine(parsed.email) : "",
      }
    } catch {
      return null
    }
  }
  const stripped = raw.replace(/[xX]$/, "").trim()
  if (!stripped) return null
  const num = Number(stripped)
  if (!Number.isFinite(num) || num <= 0) return null
  return { value: num, email: "" }
}

function applyUltraMultiplier(plan: string, acct: string, rawMult?: string): string {
  const raw = (rawMult ?? "").trim()
  if (!plan || !raw) return plan
  const dotIdx = plan.indexOf("·")
  const head = dotIdx >= 0 ? plan.slice(0, dotIdx) : plan
  const rest = dotIdx >= 0 ? plan.slice(dotIdx + 1) : ""
  if (!head.toLowerCase().includes("ultra")) return plan
  if (trailingMultiplierIndex(head) > 0) return plan
  const parsed = parseAccountMultiplier(raw)
  if (!parsed) return plan
  if (parsed.email && parsed.email.toLowerCase() !== acct.toLowerCase()) return plan
  const tag = formatMultiplierTag(parsed.value)
  if (!tag) return plan
  return dotIdx >= 0 ? `${head}${tag}·${rest}` : `${head}${tag}`
}

function buildAccountSeg(
  f: RenderFields,
  lvl: number,
  avail: number,
  haikitAccount?: string,
  haikitAccountMultiplier?: string,
): string {
  const rawAcct = rawAccountText(f, haikitAccount)
  const acct = rawAcct ? truncHead(rawAcct, 40) : ""
  const plan = applyUltraMultiplier(planName(f.planTier ?? ""), rawAcct, haikitAccountMultiplier)
  if (!acct && !plan) return ""
  if (!acct) {
    if (lvl <= 2 && segWidth(plan) <= avail) return plan
    return ""
  }
  if (lvl >= 4 || avail <= 0) return ""
  if (plan && lvl <= 2) {
    const planPart = `(${plan})`
    const full = acct + planPart
    if (segWidth(full) <= avail) return full
    const pw = segWidth(planPart)
    if (avail >= pw + 2) return truncHead(acct, avail - pw) + planPart
    if (segWidth(plan) <= avail) return plan
    return ""
  }
  if (lvl <= 3) {
    if (segWidth(acct) <= avail) return acct
    if (lvl === 0) return acct
    if (avail >= 2) return truncHead(acct, avail)
  }
  return ""
}

function line2At(
  f: RenderFields,
  lvl: number,
  wt: number,
  bill: RenderBilling,
  haikitAccount?: string,
  haikitAccountMultiplier?: string,
): string {
  const parts: string[] = []
  const b = billingSeg(bill, lvl)
  if (b) parts.push(b)
  const q = quotaSeg(f.quotas, lvl)
  if (q) parts.push(q)
  const cu = oneLine(f.channelUsage ?? "")
  if (cu && lvl <= 3) parts.push(cu)
  // MCP count first, then the rate, then the model it describes.
  if ((f.mcpEnabled ?? 0) > 0 && lvl <= 2) {
    parts.push(`MCP×${f.mcpEnabled}`)
  }
  const pt = perfTailSeg(f, lvl)
  if (pt) parts.push(pt)
  let model = modelSeg(f)
  if (lvl >= 4) {
    const limit = Math.max(20, Math.trunc(wt / 2))
    model = truncHead(model, limit)
  }
  if (model) parts.push(model)
  const ver = oneLine(f.version ?? "")
  if (lvl <= 2 && ver) parts.push(`v${ver}`)

  const rest = parts.join(" | ")
  if (bill.account) return rest

  const avail = rest ? wt - segWidth(rest) - 3 : wt
  const acctSeg = buildAccountSeg(f, lvl, avail, haikitAccount, haikitAccountMultiplier)
  if (acctSeg) return rest ? `${acctSeg} | ${rest}` : acctSeg
  return rest
}

function buildLine2(
  f: RenderFields,
  wt: number,
  bill: RenderBilling,
  haikitAccount?: string,
  haikitAccountMultiplier?: string,
): string {
  for (let lvl = 0; lvl <= 4; lvl++) {
    const line = line2At(f, lvl, wt, bill, haikitAccount, haikitAccountMultiplier)
    if (segWidth(line) <= wt) return line
  }
  const line = line2At(f, 4, wt, bill, haikitAccount, haikitAccountMultiplier)
  return segWidth(line) > wt ? truncHead(line, wt) : line
}

function sessionLabel(f: RenderFields): string {
  const s = oneLine(f.session ?? "")
  if (s) return s
  return oneLine(baseName(f.dir ?? ""))
}

function layoutLine1(
  f: RenderFields,
  disp: string,
  gitSeg: string,
  ctx: string,
  perf: string,
  wt: number,
): [string, string, number] {
  let right = `${ctx} | ${perf}`
  const avail = wt - segWidth(right) - 4
  let gs = gitSeg
  if (gs && segWidth(gs) > avail) {
    gs = avail < 3 ? "" : truncHead(gs, avail)
  }
  const gw = segWidth(gs)
  const dirmax = Math.max(3, wt - segWidth(right) - gw - 1)
  const left = truncTail(disp, dirmax) + gs
  const lw = segWidth(left)

  const sn = sessionLabel(f)
  if (sn) {
    const budget = wt - lw - segWidth(right) - 3
    if (budget >= 6) {
      right += " | " + truncHead(sn, budget)
    }
  }
  const gap = Math.max(1, wt - segWidth(left) - segWidth(right))
  return [left, right, gap]
}

export function buildLayout(
  rawFields: RenderFields,
  probeW: number,
  git: RenderGit = {},
  rawBill: RenderBilling = {},
  opts: RenderOptions = {},
): RenderLayout {
  const f = normalizeFields(rawFields)
  const bill: RenderBilling = {
    label: oneLine(rawBill.label ?? ""),
    text: oneLine(rawBill.text ?? ""),
    stale: rawBill.stale,
    account: oneLine(rawBill.account ?? ""),
    expiring: oneLine(rawBill.expiring ?? ""),
  }
  const wt = Math.max(20, Math.trunc(probeW))
  const home = opts.homeDir ?? (process.env.USERPROFILE || process.env.HOME || "")
  const disp = oneLine(displayPath(f.dir ?? "", home))
  const gitSeg = gitSegment(git, f.worktree ?? "")
  const [ctx, usedPct] = contextSegWithPct(f)

  let l1l = ""
  let l1r = ""
  let gap = 1
  for (const perf of perfTiers(f)) {
    ;[l1l, l1r, gap] = layoutLine1(f, disp, gitSeg, ctx, perf, wt)
    if (segWidth(l1l) + gap + segWidth(l1r) <= wt) break
  }

  if (segWidth(l1l) + gap + segWidth(l1r) > wt) {
    if (segWidth(l1l) > wt - 2) l1l = truncTail(l1l, wt - 2)
    const budget = Math.max(1, wt - segWidth(l1l) - 1)
    l1r = truncHead(l1r, budget)
    gap = Math.max(1, wt - segWidth(l1l) - segWidth(l1r))
  }
  if (segWidth(l1l) + gap + segWidth(l1r) > wt) {
    l1r = ""
    if (segWidth(l1l) > wt - 1) l1l = truncTail(l1l, wt - 1)
  }

  const l2 = buildLine2(f, wt, bill, opts.haikitAccount, opts.haikitAccountMultiplier)
  return {
    width: probeW,
    container: wt,
    line1Left: l1l,
    line1Right: l1r,
    line2: l2,
    usedPct,
  }
}
