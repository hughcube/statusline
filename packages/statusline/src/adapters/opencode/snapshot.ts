import { fmtTokens, type Quota, type RenderFields } from "../../render.ts"
import { defaultCacheDir, readAntigravityObservation } from "../../cache.ts"

export interface TokenBag {
  input?: number
  output?: number
  reasoning?: number
  cache?: {
    read?: number
    write?: number
  }
}

export interface ModelRef {
  providerID?: string
  id?: string
  modelID?: string
  variant?: string
}

export interface ModelCatalogEntry {
  providerID?: string
  id?: string
  modelID?: string
  name?: string
  limit?: {
    context?: number
  }
}

export interface ProviderEntry {
  id?: string
  integrationID?: string
  name?: string
}

export interface IntegrationConnection {
  type?: string
  label?: string
  name?: string
}

export interface IntegrationEntry {
  id?: string
  name?: string
  connections?: IntegrationConnection[]
}

export interface AssistantMessageLike {
  type?: string
  model?: ModelRef
  tokens?: TokenBag
  time?: {
    created?: number
    completed?: number
  }
}

export interface McpServerLike {
  name?: string
  status?: string | { type?: string }
  disabled?: boolean
}

export interface UsageMeterLike {
  percent?: number
  limited?: boolean
  resetsAt?: number
}

export interface UsageBudgetLike {
  limit?: number
  spent?: number
  picked?: boolean
  resetsAt?: number
}

export interface UsageLimitsLike {
  go?: {
    rolling?: UsageMeterLike
    weekly?: UsageMeterLike
    monthly?: UsageMeterLike
  }
  budgets?: UsageBudgetLike[]
}

export interface SessionStatsModelEntry {
  model?: ModelRef
  steps?: number
  tokens?: TokenBag
  cost?: number
}

export interface SessionStatsLike {
  models?: SessionStatsModelEntry[]
}

export interface ProviderUsageTotals {
  tokens: number
  cost: number
  steps: number
}

export interface FooterBadges {
  mcpIssues: number
  runningSubagents: number
  runningShells: number
  runningScripts: number
  runningJobs: number
  pendingApprovals: number
  isStreaming: boolean
}

export interface OpenCodeSnapshot {
  directory: string
  worktree?: string
  sessionID?: string
  sessionTitle?: string
  agentName?: string
  version?: string
  nowTs: number
  sessionModel?: ModelRef
  selectedModel?: ModelRef
  sessionTokens?: TokenBag
  messages?: AssistantMessageLike[]
  modelCatalog?: ModelCatalogEntry[]
  providers?: ProviderEntry[]
  integrations?: IntegrationEntry[]
  costUSD?: number
  streamingSpeedTPS?: number
  mcpServers?: McpServerLike[]
  usageLimits?: UsageLimitsLike | null
  dayStats?: SessionStatsLike | null
  monthStats?: SessionStatsLike | null
  runningSubagents?: number
  runningShells?: number
  runningScripts?: number
  pendingApprovals?: number
  cacheDir?: string
  enableAntigravityQuota?: boolean
}

function isUUID(s: string): boolean {
  if (/^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i.test(s)) return true
  return /^[0-9a-f]{32}$/i.test(s)
}

export function resolveAccountAndPlan(
  providerID: string | undefined,
  providers: ProviderEntry[] = [],
  integrations: IntegrationEntry[] = [],
): { email: string; planTier: string } {
  if (!providerID) return { email: "", planTier: "" }
  const prov = providers.find((p) => p?.id === providerID)
  const planTier = prov?.name?.trim() || ""
  const integID = prov?.integrationID || providerID
  const integ = integrations.find((i) => i?.id === integID)

  let email = ""
  for (const conn of integ?.connections ?? []) {
    const label = conn?.label?.trim() || ""
    if (!label) continue
    if (/^api\s*key$/i.test(label)) continue
    email = label
    break
  }
  return { email, planTier }
}

function normalizeResetMs(v: number | undefined): number | undefined {
  if (typeof v !== "number" || !Number.isFinite(v) || v <= 0) return undefined
  // Normalize Unix seconds (< 1e12) to milliseconds.
  return v < 1e12 ? v * 1000 : v
}

export function parseUsageLimitsQuotas(limits: UsageLimitsLike | null | undefined): Quota[] {
  if (!limits || typeof limits !== "object") return []
  const out: Quota[] = []
  if (limits.go) {
    const r = limits.go.rolling
    const w = limits.go.weekly
    const used5 = typeof r?.percent === "number" && Number.isFinite(r.percent) ? Math.round(r.percent) : -1
    const used7 = typeof w?.percent === "number" && Number.isFinite(w.percent) ? Math.round(w.percent) : -1
    if (used5 >= 0 || used7 >= 0) {
      out.push({
        label: "Go",
        used5,
        used7,
        reset5Ms: normalizeResetMs(r?.resetsAt),
        reset7Ms: normalizeResetMs(w?.resetsAt),
      })
    }
  }
  if (out.length === 0 && Array.isArray(limits.budgets) && limits.budgets.length > 0) {
    const active =
      limits.budgets.find((b) => b?.picked && (b.limit ?? 0) > 0) ??
      limits.budgets.find((b) => (b?.limit ?? 0) > 0)
    if (active && (active.limit ?? 0) > 0) {
      const pct = Math.min(100, Math.round(((active.spent ?? 0) / active.limit!) * 100))
      out.push({
        label: "Budget",
        used5: pct,
        used7: -1,
        reset5Ms: normalizeResetMs(active.resetsAt),
      })
    }
  }
  return out
}

export function aggregateProviderStats(
  stats: SessionStatsLike | null | undefined,
  providerID: string | undefined,
): ProviderUsageTotals {
  if (!stats?.models || !providerID) return { tokens: 0, cost: 0, steps: 0 }
  let tokens = 0
  let cost = 0
  let steps = 0
  for (const entry of stats.models) {
    if (!entry || entry.model?.providerID !== providerID) continue
    const tk = entry.tokens
    if (tk) {
      tokens +=
        (tk.input ?? 0) +
        (tk.output ?? 0) +
        (tk.reasoning ?? 0) +
        (tk.cache?.read ?? 0) +
        (tk.cache?.write ?? 0)
    }
    if (typeof entry.cost === "number" && entry.cost > 0) cost += entry.cost
    if (typeof entry.steps === "number" && entry.steps > 0) steps += entry.steps
  }
  return { tokens, cost, steps }
}

export function formatChannelUsage(day: ProviderUsageTotals, month: ProviderUsageTotals): string {
  const useCost = day.cost >= 0.005 || month.cost >= 0.005
  if (useCost) {
    const d = day.cost >= 0.005 ? `1d:$${day.cost.toFixed(2)}` : ""
    const m = month.cost >= 0.005 ? `30d:$${month.cost.toFixed(2)}` : ""
    if (d && m) return `${d}/${m}`
    return d || m
  }
  const d = day.tokens > 0 ? `1d:${fmtTokens(day.tokens)}` : ""
  const m = month.tokens > 0 ? `30d:${fmtTokens(month.tokens)}` : ""
  if (d && m) return `${d}/${m}`
  return d || m
}

function mcpStatusType(server: McpServerLike): string {
  if (server.disabled) return "disabled"
  if (typeof server.status === "string") return server.status.toLowerCase()
  if (server.status && typeof server.status.type === "string") {
    return server.status.type.toLowerCase()
  }
  return "connected"
}

export function collectOpenCodeFields(snap: OpenCodeSnapshot): {
  fields: RenderFields
  badges: FooterBadges
} {
  const assistants = (snap.messages ?? []).filter((m) => m && m.type === "assistant")
  let lastAssistant: AssistantMessageLike | undefined
  let lastWithTokens: AssistantMessageLike | undefined
  let maxAssistantTs = -1
  let maxTokensTs = -1

  for (const m of assistants) {
    const ts = typeof m.time?.created === "number" ? m.time.created : 0
    if (ts >= maxAssistantTs) {
      maxAssistantTs = ts
      lastAssistant = m
    }
    const tk = m.tokens
    const sum = tk
      ? (tk.input ?? 0) + (tk.output ?? 0) + (tk.reasoning ?? 0) + (tk.cache?.read ?? 0) + (tk.cache?.write ?? 0)
      : 0
    if (sum > 0 && ts >= maxTokensTs) {
      maxTokensTs = ts
      lastWithTokens = m
    }
  }

  const targetMsg = lastWithTokens ?? lastAssistant
  const activeModel = snap.selectedModel ?? snap.sessionModel ?? targetMsg?.model
  const catalog = snap.modelCatalog ?? []

  let providerID = ""
  let modelName = ""
  let variant = ""
  let contextLimit = 0

  if (activeModel) {
    providerID = activeModel.providerID ?? ""
    const rawID = activeModel.id ?? activeModel.modelID ?? ""
    variant = typeof activeModel.variant === "string" && activeModel.variant !== "default" ? activeModel.variant : ""
    const found = catalog.find(
      (entry) => entry && entry.providerID === providerID && (entry.id === rawID || entry.modelID === rawID),
    )
    modelName = found?.name || rawID || providerID || ""
    contextLimit = found?.limit?.context ?? 0
  }

  const turn = targetMsg?.tokens
  const turnIn = turn?.input ?? 0
  const turnOut = turn?.output ?? 0
  const turnReasoning = turn?.reasoning ?? 0
  const cacheRead = turn?.cache?.read ?? 0
  const cacheCreate = turn?.cache?.write ?? 0
  const contextUsed = turnIn + cacheRead + cacheCreate + turnOut + turnReasoning
  const usedPct =
    contextLimit > 0 ? Math.min(100, Number(((contextUsed / contextLimit) * 100).toFixed(2))) : null

  const sesTokens = snap.sessionTokens
  const inTokens = sesTokens
    ? (sesTokens.input ?? 0) + (sesTokens.cache?.read ?? 0) + (sesTokens.cache?.write ?? 0)
    : turnIn + cacheRead + cacheCreate
  const outTokens = sesTokens ? (sesTokens.output ?? 0) : turnOut

  const isStreaming = Boolean(
    lastAssistant && typeof lastAssistant.time?.created === "number" && !lastAssistant.time?.completed,
  )
  let durMS = 0
  if (isStreaming && typeof lastAssistant?.time?.created === "number") {
    durMS = Math.max(0, snap.nowTs - lastAssistant.time.created)
  } else if (
    typeof targetMsg?.time?.created === "number" &&
    typeof targetMsg?.time?.completed === "number" &&
    targetMsg.time.completed > targetMsg.time.created
  ) {
    durMS = targetMsg.time.completed - targetMsg.time.created
  }

  let speedTPS =
    typeof snap.streamingSpeedTPS === "number" &&
    Number.isFinite(snap.streamingSpeedTPS) &&
    snap.streamingSpeedTPS >= 0.05 &&
    snap.streamingSpeedTPS <= 2000
      ? snap.streamingSpeedTPS
      : 0
  if (speedTPS === 0) {
    // Fall back to the most recent completed assistant message that produced
    // output/reasoning tokens so t/s does not vanish on pure tool-call turns.
    const produced = turnOut + turnReasoning
    if (!isStreaming && produced > 0 && durMS > 0) {
      speedTPS = (produced / durMS) * 1000
    } else {
      let bestTs = -1
      for (const m of assistants) {
        const c = m.time?.created
        const end = m.time?.completed
        if (typeof c !== "number" || typeof end !== "number" || end <= c) continue
        const p = (m.tokens?.output ?? 0) + (m.tokens?.reasoning ?? 0)
        if (p <= 0) continue
        if (c >= bestTs) {
          bestTs = c
          speedTPS = (p / (end - c)) * 1000
        }
      }
    }
  }

  let mcpEnabled = 0
  let mcpIssues = 0
  for (const srv of snap.mcpServers ?? []) {
    if (!srv) continue
    const st = mcpStatusType(srv)
    if (st === "connected") mcpEnabled++
    else if (st === "failed" || st === "needs_auth" || st === "needsauth" || st === "error") mcpIssues++
  }

  const { email, planTier } = resolveAccountAndPlan(providerID, snap.providers, snap.integrations)
  let quotas = parseUsageLimitsQuotas(snap.usageLimits)
  if (quotas.length === 0 && snap.enableAntigravityQuota === true && email) {
    const obs = readAntigravityObservation(snap.cacheDir ?? defaultCacheDir(), email, snap.nowTs)
    if (obs) quotas = obs.quotas
  }
  const channelUsage = formatChannelUsage(
    aggregateProviderStats(snap.dayStats, providerID),
    aggregateProviderStats(snap.monthStats, providerID),
  )

  const rawTitle = snap.sessionTitle?.trim() || ""
  const session = rawTitle && rawTitle !== snap.sessionID && !isUUID(rawTitle) ? rawTitle : ""

  const fields: RenderFields = {
    dir: snap.directory,
    worktree: snap.worktree,
    model: modelName,
    version: snap.version,
    session,
    inTokens,
    outTokens,
    cacheRead,
    cacheCreate,
    ctxSize: contextLimit,
    ctxUsed: contextLimit <= 0 && targetMsg ? contextUsed : null,
    usedPct,
    costUSD: typeof snap.costUSD === "number" && snap.costUSD > 0 ? snap.costUSD : 0,
    speedTPS: Number.isFinite(speedTPS) && speedTPS >= 0.05 && speedTPS <= 2000 ? speedTPS : 0,
    durMS,
    effort: variant,
    email,
    planTier,
    channelUsage,
    quotas,
    mcpEnabled,
  }

  const runningSubagents = snap.runningSubagents ?? 0
  const runningShells = snap.runningShells ?? 0
  const runningScripts = snap.runningScripts ?? 0

  return {
    fields,
    badges: {
      mcpIssues,
      runningSubagents,
      runningShells,
      runningScripts,
      runningJobs: runningSubagents + runningShells + runningScripts,
      pendingApprovals: snap.pendingApprovals ?? 0,
      isStreaming,
    },
  }
}
