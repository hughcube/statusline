import test from "node:test"
import assert from "node:assert/strict"
import { execFileSync } from "node:child_process"
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs"
import { tmpdir } from "node:os"
import { dirname, join, resolve } from "node:path"
import { fileURLToPath } from "node:url"
import { buildLayout, probeGitStats, readAntigravityObservation } from "../src/index.ts"
import {
  aggregateProviderStats,
  collectOpenCodeFields,
  formatChannelUsage,
  parseUsageLimitsQuotas,
  resolveAccountAndPlan,
} from "../src/adapters/opencode/snapshot.ts"

const __dirname = dirname(fileURLToPath(import.meta.url))
const repoRoot = resolve(__dirname, "..", "..", "..")

test("resolveAccountAndPlan distinguishes Google channel and omits API key placeholder", () => {
  const providers = [
    { id: "google-ai-plan", integrationID: "google-ai-plan", name: "Google AI Ultra plan" },
    { id: "deepseek", integrationID: "deepseek", name: "DeepSeek" },
  ]
  const integrations = [
    { id: "google-ai-plan", connections: [{ type: "credential", label: "xinranapp@gmail.com" }] },
    { id: "deepseek", connections: [{ type: "credential", label: "API key" }] },
  ]

  const g = resolveAccountAndPlan("google-ai-plan", providers, integrations)
  assert.deepEqual(g, { email: "xinranapp@gmail.com", planTier: "Google AI Ultra plan" })

  const d = resolveAccountAndPlan("deepseek", providers, integrations)
  assert.deepEqual(d, { email: "", planTier: "DeepSeek" })

  const layout = buildLayout(
    { dir: "/proj", model: "Gemini 4 Neon", ctxSize: 1_000_000, email: g.email, planTier: g.planTier, version: "2.5.1" },
    140,
  )
  assert.match(layout.line2, /xinranapp@gmail\.com\(Google Ultra\)/)
})

test("parseUsageLimitsQuotas supports OpenCode Go meters and budget fallback", () => {
  const goQuotas = parseUsageLimitsQuotas({
    go: {
      rolling: { percent: 24.6, limited: false, resetsAt: 1_762_473_600_000 },
      weekly: { percent: 51.2, limited: false, resetsAt: 1_762_992_000_000 },
    },
  })
  assert.equal(goQuotas.length, 1)
  assert.equal(goQuotas[0].label, "Go")
  assert.equal(goQuotas[0].used5, 25)
  assert.equal(goQuotas[0].used7, 51)
  assert.equal(goQuotas[0].reset5Ms, 1_762_473_600_000)

  const budgetQuotas = parseUsageLimitsQuotas({
    budgets: [{ limit: 50, spent: 20, picked: true, resetsAt: 1_762_992_000_000 }],
  })
  assert.equal(budgetQuotas.length, 1)
  assert.equal(budgetQuotas[0].label, "Budget")
  assert.equal(budgetQuotas[0].used5, 40)
})

test("readAntigravityObservation parses P/G/Argon quotas and enforces staleness window", () => {
  const cacheDir = mkdtempSync(join(tmpdir(), "statusline-obs-"))
  try {
    const obsDir = join(cacheDir, "observations", "antigravity")
    mkdirSync(obsDir, { recursive: true })
    const now = Date.parse("2026-12-11T04:00:00Z")
    writeFileSync(
      join(obsDir, "user@example.com.json"),
      JSON.stringify({
        captured_at: "2026-12-11T03:30:00Z",
        source: "statusline",
        email: "user@example.com",
        plan_tier: "Google AI Ultra",
        quota: {
          "3p-5h": { remaining_fraction: 0.68, reset_time: "2026-12-11T08:00:00Z" },
          "3p-weekly": { remaining_fraction: 0.85, reset_time: "2026-12-15T00:00:00Z" },
          "gemini-5h": { remaining_fraction: 0.64, reset_time: "2026-12-11T08:00:00Z" },
          "gemini-argon-wtu-weekly": { remaining_fraction: 0.5, reset_time: "2026-12-15T00:00:00Z" },
        },
      }),
    )

    const fresh = readAntigravityObservation(cacheDir, "user@example.com", now)
    assert.ok(fresh)
    assert.equal(fresh.quotas.length, 3)
    assert.equal(fresh.quotas[0].label, "P")
    assert.equal(fresh.quotas[0].used5, 32)
    assert.equal(fresh.quotas[0].used7, 15)
    assert.equal(fresh.quotas[1].label, "G")
    assert.equal(fresh.quotas[1].used5, 36)
    assert.equal(fresh.quotas[2].label, "Argon")
    assert.equal(fresh.quotas[2].used7, 50)

    const expired = readAntigravityObservation(cacheDir, "user@example.com", now + 3 * 60 * 60 * 1000)
    assert.equal(expired, null)
  } finally {
    rmSync(cacheDir, { recursive: true, force: true })
  }
})

test("collectOpenCodeFields computes completed tokens/s, account/plan, and badges", () => {
  const completed = collectOpenCodeFields({
    directory: repoRoot,
    sessionID: "ses_1",
    sessionTitle: "测试标题",
    agentName: "build",
    version: "2.5.1",
    nowTs: 200_000,
    messages: [
      {
        type: "assistant",
        model: { providerID: "google-ai-plan", id: "gemini-4-neon", variant: "high" },
        tokens: { input: 10_000, output: 1_500, reasoning: 500, cache: { read: 50_000 } },
        time: { created: 100_000, completed: 125_000 },
      },
    ],
    modelCatalog: [
      { providerID: "google-ai-plan", id: "gemini-4-neon", name: "Gemini 4 Neon", limit: { context: 1_000_000 } },
    ],
    providers: [{ id: "google-ai-plan", integrationID: "google-ai-plan", name: "Google AI Ultra plan" }],
    integrations: [{ id: "google-ai-plan", connections: [{ label: "xinranapp@gmail.com" }] }],
    costUSD: 0.25,
    mcpServers: [{ status: { type: "connected" } }, { status: { type: "failed" } }],
    pendingApprovals: 1,
    runningSubagents: 2,
    runningShells: 1,
    runningScripts: 1,
    enableAntigravityQuota: false,
  })

  assert.equal(completed.fields.speedTPS, 80)
  assert.equal(completed.fields.durMS, 25_000)
  assert.equal(completed.fields.style, undefined)
  assert.equal(completed.fields.email, "xinranapp@gmail.com")
  assert.equal(completed.fields.planTier, "Google AI Ultra plan")
  assert.equal(completed.fields.mcpEnabled, 1)
  assert.equal(completed.badges.mcpIssues, 1)
  assert.equal(completed.badges.pendingApprovals, 1)
  assert.equal(completed.badges.runningSubagents, 2)
  assert.equal(completed.badges.runningShells, 1)
  assert.equal(completed.badges.runningScripts, 1)
  assert.equal(completed.badges.runningJobs, 4)
  assert.equal(completed.badges.isStreaming, false)

  const switched = collectOpenCodeFields({
    directory: repoRoot,
    sessionID: "ses_1",
    agentName: "build",
    version: "2.5.1",
    nowTs: 200_000,
    selectedModel: { providerID: "deepseek", id: "deepseek-v4-flash", variant: "max" },
    messages: [
      {
        type: "assistant",
        model: { providerID: "google-ai-plan", id: "gemini-4-neon", variant: "high" },
        tokens: { input: 10_000, output: 1_500 },
        time: { created: 100_000, completed: 125_000 },
      },
    ],
    modelCatalog: [
      { providerID: "google-ai-plan", id: "gemini-4-neon", name: "Gemini 4 Neon", limit: { context: 1_000_000 } },
      { providerID: "deepseek", id: "deepseek-v4-flash", name: "DeepSeek V4 Flash", limit: { context: 1_000_000 } },
    ],
    providers: [
      { id: "google-ai-plan", integrationID: "google-ai-plan", name: "Google AI Ultra plan" },
      { id: "deepseek", integrationID: "deepseek", name: "DeepSeek" },
    ],
    integrations: [
      { id: "google-ai-plan", connections: [{ label: "xinranapp@gmail.com" }] },
      { id: "deepseek", connections: [{ label: "API key" }] },
    ],
  })
  assert.equal(switched.fields.model, "DeepSeek V4 Flash")
  assert.equal(switched.fields.effort, "max")
  assert.equal(switched.fields.planTier, "DeepSeek")
  assert.equal(switched.fields.email, "")
  assert.equal(switched.fields.style, undefined)

  // Live sampled streaming speed wins over tool-wait-diluted wall duration,
  // and tool-only final turns fall back to the last completed output turn.
  const withSampledSpeed = collectOpenCodeFields({
    directory: repoRoot,
    sessionID: "ses_2",
    nowTs: 200_000,
    streamingSpeedTPS: 68.5,
    messages: [
      {
        type: "assistant",
        tokens: { input: 5_000, output: 300 },
        time: { created: 100_000, completed: 190_000 }, // 90s wall due to tool wait
      },
    ],
  })
  assert.equal(withSampledSpeed.fields.speedTPS, 68.5)

  const toolTurnFallback = collectOpenCodeFields({
    directory: repoRoot,
    sessionID: "ses_3",
    nowTs: 250_000,
    messages: [
      {
        type: "assistant",
        tokens: { input: 5_000, output: 1_200, reasoning: 300 },
        time: { created: 100_000, completed: 120_000 }, // 75 t/s
      },
      {
        type: "assistant",
        tokens: { input: 6_000, output: 0 },
        time: { created: 200_000 }, // streaming tool step with no deltas yet
      },
    ],
  })
  assert.equal(toolTurnFallback.fields.speedTPS, 75)
})

test("probeGitStats inspects an isolated git repository asynchronously", async () => {
  const dir = mkdtempSync(join(tmpdir(), "statusline-git-"))
  try {
    const git = (args) => execFileSync("git", args, { cwd: dir, stdio: "pipe" })
    git(["init", "-b", "demo-branch"])
    git(["config", "user.name", "Test"])
    git(["config", "user.email", "test@example.com"])
    writeFileSync(join(dir, "a.txt"), "line1\n")
    git(["add", "a.txt"])
    git(["commit", "--no-verify", "--no-gpg-sign", "-m", "chore: init"])
    writeFileSync(join(dir, "a.txt"), "line1\nline2\nline3\n")
    writeFileSync(join(dir, "untracked.txt"), "hi\n")

    const stats = await probeGitStats(dir)
    assert.ok(stats)
    assert.equal(stats.branch, "demo-branch")
    assert.equal(stats.dirty, 2)
    assert.equal(stats.add, 2)
    assert.equal(stats.del, 0)
  } finally {
    rmSync(dir, { recursive: true, force: true })
  }
})

test("aggregateProviderStats and formatChannelUsage format subscription tokens vs paid USD", () => {
  const monthStats = {
    models: [
      {
        model: { providerID: "google-ai-plan", id: "gemini-4-neon" },
        steps: 600,
        tokens: { input: 7_200_000, output: 500_000, reasoning: 300_000, cache: { read: 195_700_000, write: 0 } },
        cost: 0,
      },
      {
        model: { providerID: "google-ai-plan", id: "gemini-3.5-flash-lite" },
        steps: 90,
        tokens: { input: 1_300_000, output: 50_000, reasoning: 50_000, cache: { read: 3_300_000, write: 0 } },
        cost: 0,
      },
      {
        model: { providerID: "deepseek", id: "deepseek-v4-flash" },
        steps: 300,
        tokens: { input: 4_000_000, output: 100_000, cache: { read: 100_000_000, write: 0 } },
        cost: 1.61,
      },
    ],
  }
  const dayStats = {
    models: [
      {
        model: { providerID: "google-ai-plan", id: "gemini-4-neon" },
        steps: 280,
        tokens: { input: 2_400_000, output: 200_000, reasoning: 100_000, cache: { read: 47_700_000, write: 0 } },
        cost: 0,
      },
      {
        model: { providerID: "deepseek", id: "deepseek-v4-flash" },
        steps: 40,
        tokens: { input: 500_000, output: 20_000 },
        cost: 0.42,
      },
    ],
  }

  const gDay = aggregateProviderStats(dayStats, "google-ai-plan")
  const gMonth = aggregateProviderStats(monthStats, "google-ai-plan")
  assert.equal(formatChannelUsage(gDay, gMonth), "1d:50.4M/30d:208.4M")

  const dDay = aggregateProviderStats(dayStats, "deepseek")
  const dMonth = aggregateProviderStats(monthStats, "deepseek")
  assert.equal(formatChannelUsage(dDay, dMonth), "1d:$0.42/30d:$1.61")

  const { fields } = collectOpenCodeFields({
    directory: repoRoot,
    nowTs: 200_000,
    selectedModel: { providerID: "google-ai-plan", id: "gemini-4-neon" },
    modelCatalog: [{ providerID: "google-ai-plan", id: "gemini-4-neon", name: "Gemini 4 Neon", limit: { context: 1_000_000 } }],
    providers: [{ id: "google-ai-plan", integrationID: "google-ai-plan", name: "Google AI Ultra plan" }],
    integrations: [{ id: "google-ai-plan", connections: [{ label: "xinranapp@gmail.com" }] }],
    dayStats,
    monthStats,
  })
  assert.equal(fields.channelUsage, "1d:50.4M/30d:208.4M")
  const layout = buildLayout(fields, 160)
  assert.match(layout.line2, /xinranapp@gmail\.com\(Google Ultra\) \| 1d:50\.4M\/30d:208\.4M/)
})

test("buildLayout and snapshot guard non-finite numbers and normalize seconds resetsAt", () => {
  const layout = buildLayout(
    {
      dir: "C:/repo",
      model: "Gemini 4 Neon",
      usedPct: Number.POSITIVE_INFINITY,
      speedTPS: Number.POSITIVE_INFINITY,
    },
    120,
  )
  assert.ok(!layout.line1Right.includes("Infinity"))
  assert.ok(!layout.line2.includes("Infinity"))

  const quotas = parseUsageLimitsQuotas({
    go: { rolling: { percent: 12.4, resetsAt: 1_762_473_600 } },
  })
  assert.equal(quotas.length, 1)
  assert.equal(quotas[0].reset5Ms, 1_762_473_600_000)

  const { fields } = collectOpenCodeFields({
    directory: "C:/repo",
    nowTs: 100_000,
    selectedModel: { providerID: "deepseek", id: "" },
    streamingSpeedTPS: Number.POSITIVE_INFINITY,
    messages: [
      {
        type: "assistant",
        tokens: { reasoning: 500 },
        time: { created: 90_000, completed: 95_000 },
      },
    ],
  })
  assert.equal(fields.model, "deepseek")
  assert.equal(fields.speedTPS, 100)

  // Unknown model catalog (contextLimit == 0) passes active turn ctxUsed instead
  // of letting buildLayout fall back to cumulative sessionTokens.
  const { fields: unknownModelFields } = collectOpenCodeFields({
    directory: "C:/repo",
    nowTs: 100_000,
    selectedModel: { providerID: "custom", id: "unlisted-model" },
    sessionTokens: { input: 500_000, cache: { read: 2_000_000 }, output: 100_000 },
    messages: [
      {
        type: "assistant",
        tokens: { input: 10_000, cache: { read: 30_000 }, output: 5_000 },
        time: { created: 90_000, completed: 95_000 },
      },
    ],
  })
  assert.equal(unknownModelFields.ctxUsed, 45_000)
  const unknownLayout = buildLayout(unknownModelFields, 140)
  assert.match(unknownLayout.line1Right, /^45\.0K \| /)
})
