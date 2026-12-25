import test from "node:test"
import assert from "node:assert/strict"
import { execFileSync, spawnSync } from "node:child_process"
import { mkdtempSync, readFileSync, rmSync } from "node:fs"
import { tmpdir } from "node:os"
import { dirname, join, resolve } from "node:path"
import { fileURLToPath } from "node:url"
import { buildLayout } from "../src/index.ts"

const __dirname = dirname(fileURLToPath(import.meta.url))
const repoRoot = resolve(__dirname, "..", "..", "..")

const tempRoot = mkdtempSync(join(tmpdir(), "statusline-parity-"))
const binName = process.platform === "win32" ? "statusline-parity.exe" : "statusline-parity"
const goBin = join(tempRoot, binName)

test.before(() => {
  execFileSync("go", ["build", "-o", goBin, "./cmd/statusline"], {
    cwd: repoRoot,
    stdio: "pipe",
  })
})

test.after(() => {
  rmSync(tempRoot, { recursive: true, force: true })
})

test("style.json in packages/statusline is byte-identical to internal/render/style.json", () => {
  const goStyle = readFileSync(join(repoRoot, "internal", "render", "style.json"), "utf8").replaceAll("\r\n", "\n")
  const tsStyle = readFileSync(join(repoRoot, "packages", "statusline", "src", "style.json"), "utf8").replaceAll("\r\n", "\n")
  assert.equal(tsStyle, goStyle)
})

function runGoJSON(payload, width, homeDir, extraEnv = {}) {
  const res = spawnSync(goBin, ["bar", "--agent", "opencode", "--format", "json", "--width", String(width)], {
    input: JSON.stringify(payload),
    encoding: "utf8",
    windowsHide: true,
    env: {
      ...process.env,
      HOME: homeDir,
      USERPROFILE: homeDir,
      HAIKIT_ACCOUNT: "",
      HAIKIT_ACCOUNT_MULTIPLIER: "",
      STATUSLINE_WIDTH_FILE: "",
      STATUSLINE_WIDTH: "",
      COLUMNS: "",
      STATUSLINE_TESTING: "1",
      AI_CACHE_HOME: tempRoot,
      ...extraEnv,
    },
  })
  assert.equal(res.status, 0, `go binary failed: ${res.stderr}`)
  return JSON.parse(res.stdout.trim())
}

const FIXED_HOME = "C:/Users/fixture"
const RESET5_SEC = 1_762_473_600
const RESET7_SEC = 1_762_992_000

const PARITY_CASES = [
  {
    name: "wide opencode with Google Ultra, speed, quotas, MCP and CJK title",
    width: 180,
    payload: {
      product: "opencode",
      workspace: { current_dir: "C:/Users/fixture/work/statusline", git_worktree: "feat-oc" },
      model: { display_name: "Gemini 4 Neon", variant: "high" },
      agent: { name: "build" },
      version: "2.5.1",
      session_id: "ses_1",
      session_name: "把右侧栏改成底栏",
      email: "xinranapp@gmail.com",
      plan_tier: "Google AI Ultra plan",
      channel_usage: "1d:50.4M/30d:213.8M",
      context_window: {
        context_window_size: 1_000_000,
        total_input_tokens: 84_000,
        total_output_tokens: 9_500,
        current_usage: { cache_read_input_tokens: 60_000, cache_creation_input_tokens: 2_000 },
        used_percentage: 15.2,
      },
      cost: { total_cost_usd: 0.28, tokens_per_second: 62.4, total_duration_ms: 90_000 },
      mcp: { enabled: 3 },
      rate_limits: {
        five_hour: { used_percentage: 23.4, resets_at: RESET5_SEC },
        seven_day: { used_percentage: 41.8, resets_at: RESET7_SEC },
      },
    },
    fields: {
      dir: "C:/Users/fixture/work/statusline",
      worktree: "feat-oc",
      model: "Gemini 4 Neon",
      effort: "high",
      version: "2.5.1",
      session: "把右侧栏改成底栏",
      email: "xinranapp@gmail.com",
      planTier: "Google AI Ultra plan",
      channelUsage: "1d:50.4M/30d:213.8M",
      ctxSize: 1_000_000,
      inTokens: 84_000,
      outTokens: 9_500,
      cacheRead: 60_000,
      cacheCreate: 2_000,
      usedPct: 15.2,
      costUSD: 0.28,
      speedTPS: 62.4,
      durMS: 90_000,
      mcpEnabled: 3,
      quotas: [{ used5: 23, used7: 41, reset5Ms: RESET5_SEC * 1000, reset7Ms: RESET7_SEC * 1000 }],
    },
  },
  {
    name: "medium width 110 degrades gracefully identically to Go",
    width: 110,
    payload: {
      product: "opencode",
      workspace: { current_dir: "C:/Users/fixture/deep/nested/project/statusline" },
      model: { display_name: "Claude Opus 4.6 (Thinking)", variant: "max" },
      agent: { name: "plan" },
      version: "2.5.1",
      session_id: "ses_2",
      session_name: "很长的一段中文测试会话名称用于验证逐字符截断一致性",
      email: "kakuturichennakrishna@gmail.com",
      plan_tier: "Google AI Pro · Trial",
      context_window: {
        context_window_size: 200_000,
        total_input_tokens: 155_000,
        total_output_tokens: 12_300,
        current_usage: { cache_read_input_tokens: 110_000, cache_creation_input_tokens: 5_000 },
        used_percentage: 78.6,
      },
      cost: { total_cost_usd: 1.45, tokens_per_second: 48.2, total_duration_ms: 125_000 },
      mcp: { enabled: 4 },
    },
    fields: {
      dir: "C:/Users/fixture/deep/nested/project/statusline",
      model: "Claude Opus 4.6 (Thinking)",
      effort: "max",
      version: "2.5.1",
      session: "很长的一段中文测试会话名称用于验证逐字符截断一致性",
      email: "kakuturichennakrishna@gmail.com",
      planTier: "Google AI Pro · Trial",
      ctxSize: 200_000,
      inTokens: 155_000,
      outTokens: 12_300,
      cacheRead: 110_000,
      cacheCreate: 5_000,
      usedPct: 78.6,
      costUSD: 1.45,
      speedTPS: 48.2,
      durMS: 125_000,
      mcpEnabled: 4,
    },
  },
  {
    name: "narrow width 48 matches Go last-resort truncation",
    width: 48,
    payload: {
      product: "opencode",
      workspace: { current_dir: "C:/Users/fixture/work/very-long-repository-name" },
      model: { display_name: "deepseek-v4-flash[1m]" },
      version: "2.5.1",
      plan_tier: "DeepSeek",
      context_window: {
        context_window_size: 1_000_000,
        total_input_tokens: 50_000,
        total_output_tokens: 4_000,
      },
      cost: { total_cost_usd: 0.05, tokens_per_second: 115.0, total_duration_ms: 35_000 },
    },
    fields: {
      dir: "C:/Users/fixture/work/very-long-repository-name",
      model: "deepseek-v4-flash[1m]",
      version: "2.5.1",
      planTier: "DeepSeek",
      ctxSize: 1_000_000,
      inTokens: 50_000,
      outTokens: 4_000,
      costUSD: 0.05,
      speedTPS: 115.0,
      durMS: 35_000,
    },
  },
]

for (const tc of PARITY_CASES) {
  test(`Go <-> TS exact parity: ${tc.name}`, () => {
    const goRes = runGoJSON(tc.payload, tc.width, FIXED_HOME)
    const tsRes = buildLayout(tc.fields, tc.width, {}, {}, { homeDir: FIXED_HOME, haikitAccount: "" })

    assert.equal(tsRes.line1Left, goRes.line1.left, "line1_left mismatch")
    assert.equal(tsRes.line1Right, goRes.line1.right, "line1_right mismatch")
    assert.equal(tsRes.line2, goRes.line2, "line2 mismatch")
    assert.equal(tsRes.usedPct, goRes.meta.used_pct, "used_pct mismatch")
    // The decode rate has exactly one home: line 2, in front of the model. The
    // session duration stays with the token counters on line 1 and never moves.
    assert.doesNotMatch(tsRes.line1Right, /t\/s/, "line 1 must never carry the rate")
    assert.doesNotMatch(tsRes.line2, /\d+[hm]\d+m?s/, "line 2 must not carry the duration")
    if (tc.width >= 180) {
      assert.match(tsRes.line2, /62\.4t\/s \| /, "line 2 carries the rate before the model")
      assert.match(tsRes.line1Right, /1m30s/, "line 1 keeps the duration")
    }
  })
}

test("Go <-> TS exact parity: HAIKIT_ACCOUNT_MULTIPLIER appends multiplier only for Ultra", () => {
  const mult = "5"
  const ultraPayload = {
    product: "opencode",
    workspace: { current_dir: "C:/Users/fixture/work/statusline" },
    model: { display_name: "Gemini 4 Hydrogen (High)" },
    version: "1.5.32",
    email: "6fengchao@gmail.com",
    plan_tier: "Google AI Ultra",
    context_window: { context_window_size: 1_000_000, total_input_tokens: 1000, total_output_tokens: 200 },
  }
  const ultraFields = {
    dir: "C:/Users/fixture/work/statusline",
    model: "Gemini 4 Hydrogen (High)",
    version: "1.5.32",
    email: "6fengchao@gmail.com",
    planTier: "Google AI Ultra",
    ctxSize: 1_000_000,
    inTokens: 1000,
    outTokens: 200,
  }
  const goUltra = runGoJSON(ultraPayload, 160, FIXED_HOME, {
    HAIKIT_ACCOUNT: "6fengchao@gmail.com",
    HAIKIT_ACCOUNT_MULTIPLIER: mult,
  })
  const tsUltra = buildLayout(ultraFields, 160, {}, {}, {
    homeDir: FIXED_HOME,
    haikitAccount: "6fengchao@gmail.com",
    haikitAccountMultiplier: mult,
  })
  assert.equal(tsUltra.line2, goUltra.line2)
  assert.match(tsUltra.line2, /6fengchao@gmail\.com\(Ultra5x\)/)

  const proPayload = { ...ultraPayload, plan_tier: "Google AI Pro" }
  const proFields = { ...ultraFields, planTier: "Google AI Pro" }
  const goPro = runGoJSON(proPayload, 160, FIXED_HOME, {
    HAIKIT_ACCOUNT: "6fengchao@gmail.com",
    HAIKIT_ACCOUNT_MULTIPLIER: mult,
  })
  const tsPro = buildLayout(proFields, 160, {}, {}, {
    homeDir: FIXED_HOME,
    haikitAccount: "6fengchao@gmail.com",
    haikitAccountMultiplier: mult,
  })
  assert.equal(tsPro.line2, goPro.line2)
  assert.match(tsPro.line2, /6fengchao@gmail\.com\(Pro\)/)
})

test("Go <-> TS exact parity: Antigravity 512K ceiling and unknown context_window_size", () => {
  const agyPayload = {
    product: "antigravity",
    workspace: { current_dir: "C:/Users/fixture/work/statusline" },
    model: { id: "gemini-4-neon-high", display_name: "Gemini Neon (High)", effort: "high" },
    version: "1.6.4",
    context_window: {
      context_window_size: 1_048_576,
      total_input_tokens: 314_000,
      total_output_tokens: 90_000,
      used_percentage: 61.3,
    },
  }
  const goRes = spawnSync(goBin, ["bar", "--agent", "antigravity", "--format", "json", "--width", "160"], {
    input: JSON.stringify(agyPayload),
    encoding: "utf8",
    windowsHide: true,
    env: {
      ...process.env,
      HOME: FIXED_HOME,
      USERPROFILE: FIXED_HOME,
      HAIKIT_ACCOUNT: "",
      HAIKIT_ACCOUNT_MULTIPLIER: "",
      STATUSLINE_WIDTH_FILE: "",
      STATUSLINE_WIDTH: "",
      COLUMNS: "",
      STATUSLINE_TESTING: "1",
      AI_CACHE_HOME: tempRoot,
    },
  })
  assert.equal(goRes.status, 0, `go binary failed: ${goRes.stderr}`)
  const goJSON = JSON.parse(goRes.stdout.trim())
  const tsRes = buildLayout(
    {
      dir: "C:/Users/fixture/work/statusline",
      model: "Gemini Neon (High)",
      effort: "high",
      version: "1.6.4",
      ctxSize: 1_048_576,
      ctxUsed: 314_000,
      usedPct: 61.3,
      inTokens: 314_000,
      outTokens: 90_000,
    },
    160,
    {},
    {},
    { homeDir: FIXED_HOME, haikitAccount: "" },
  )
  assert.equal(tsRes.line1Right, goJSON.line1.right)
  assert.equal(tsRes.usedPct, goJSON.meta.used_pct)
  assert.match(tsRes.line1Right, /^314\.0K\(61%\)/)

  // Unknown context_window_size (0) with only usedPct must not fabricate 1M tokens.
  const tsUnknown = buildLayout(
    { dir: "C:/Users/fixture/work/statusline", model: "Gemini Neon (High)", ctxSize: 0, usedPct: 61.3 },
    120,
    {},
    {},
    { homeDir: FIXED_HOME, haikitAccount: "" },
  )
  assert.match(tsUnknown.line1Right, /^61% \| /)

  // Unknown context_window_size (0) with 0 < usedPct < 0.5 prints "0%" (no fake 0.0K).
  const tsTinyPct = buildLayout(
    { dir: "C:/Users/fixture/work/statusline", model: "Gemini Neon (High)", ctxSize: 0, usedPct: 0.4 },
    120,
    {},
    {},
    { homeDir: FIXED_HOME, haikitAccount: "" },
  )
  assert.match(tsTinyPct.line1Right, /^0% \| /)

  // Single rounding when ctxUsed is explicit (59.496% -> 59%, not 60%).
  const tsSingleRound = buildLayout(
    { dir: "C:/Users/fixture/work/statusline", model: "Gemini Neon (High)", ctxSize: 1_000_000, ctxUsed: 314_000, usedPct: 59.496 },
    120,
    {},
    {},
    { homeDir: FIXED_HOME, haikitAccount: "" },
  )
  assert.match(tsSingleRound.line1Right, /^314\.0K\(59%\) \| /)

  // NaN / negative tokens never print "NaN%" or "-1.-5K".
  const tsBadNums = buildLayout(
    { dir: "C:/Users/fixture/work/statusline", model: "M", ctxSize: 100_000, inTokens: Number.NaN, outTokens: -1500, costUSD: Number.POSITIVE_INFINITY },
    120,
    {},
    {},
    { homeDir: FIXED_HOME, haikitAccount: "" },
  )
  assert.doesNotMatch(tsBadNums.line1Right, /NaN|Infinity|-/)
  assert.match(tsBadNums.line1Right, /^0\.0K\(0%\) \| In:0\.0K Out:0\.0K/)
})
