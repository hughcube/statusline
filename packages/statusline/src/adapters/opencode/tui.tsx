/** @jsxImportSource @opentui/solid */
import { createEffect, createMemo, createSignal, onCleanup, Show } from "solid-js"
import type { ColorInput } from "@opentui/core"
import { Plugin, type Context } from "@opencode/plugin/tui"
import { defaultCacheDir, probeGitStats, readGitCache } from "../../cache.ts"
import { buildLayout, type RenderGit } from "../../render.ts"
import {
  collectOpenCodeFields,
  type AssistantMessageLike,
  type IntegrationEntry,
  type McpServerLike,
  type ModelCatalogEntry,
  type ModelRef,
  type ProviderEntry,
  type SessionStatsLike,
  type TokenBag,
  type UsageLimitsLike,
} from "./snapshot.ts"

type Placement = "replace" | "append" | "prepend" | "before" | "after"

interface PluginOptions {
  placement?: Placement
  homeFooter?: boolean
  antigravityQuota?: boolean
  gitRefreshMs?: number
}

function readOptions(raw: Record<string, unknown> | undefined): PluginOptions {
  if (!raw || typeof raw !== "object") return {}
  const p = raw.placement
  const placement: Placement =
    p === "append" || p === "prepend" || p === "before" || p === "after" ? p : "replace"
  return {
    placement,
    homeFooter: raw.homeFooter !== false,
    // Google AI Ultra in OpenCode uses a separate 3P monthly allowance isolated
    // from Antigravity's 5h/weekly buckets, so never mix them by default.
    antigravityQuota: raw.antigravityQuota === true,
    gitRefreshMs: typeof raw.gitRefreshMs === "number" ? Math.max(3000, raw.gitRefreshMs) : 15_000,
  }
}

function readTerminalWidth(context: Context): number {
  const r = context.renderer as unknown as { width?: number; cols?: number; terminalWidth?: number } | undefined
  const w = r?.width ?? r?.cols ?? r?.terminalWidth ?? process.stdout.columns ?? 120
  return Math.max(24, Math.floor(w) - 8)
}

function usageColor(theme: Context["theme"], pct: number): ColorInput {
  if (pct >= 80) return theme.text.feedback.error.base
  if (pct >= 65) return theme.text.feedback.warning.base
  return theme.text.muted
}

function isRunningStatus(status: unknown): boolean {
  const kind = typeof status === "string" ? status : (status as { type?: string } | undefined)?.type
  return kind === "running" || kind === "busy" || kind === "retry"
}

function isLiveShell(sh: any, familySet: Set<string> | null): boolean {
  if (!sh || typeof sh !== "object") return false
  const st = typeof sh.status === "string" ? sh.status.toLowerCase() : ""
  if (st === "exited" || st === "completed" || st === "killed" || st === "error" || st === "cancelled") {
    return false
  }
  const ownerSid = sh.metadata?.sessionID ?? sh.sessionID
  if (ownerSid && familySet && familySet.size > 0) {
    return familySet.has(String(ownerSid))
  }
  return true
}

function pluralLabel(count: number, singular: string): string {
  return count === 1 ? `1 ${singular}` : `${count} ${singular}s`
}

function makeSlotClaim<T>(placement: Placement, target: T, render: (props: any) => any): any {
  return { [placement]: target, render }
}

export default Plugin.define({
  id: "hughcube.statusline",
  setup(context) {
    const opts = readOptions(context.options as Record<string, unknown> | undefined)
    const placement = opts.placement ?? "replace"
    const cacheDir = defaultCacheDir()

    const [globalTick, setGlobalTick] = createSignal(0)
    const [termWidth, setTermWidth] = createSignal(readTerminalWidth(context))
    const [boxWidth, setBoxWidth] = createSignal<number | null>(null)
    const [usageLimits, setUsageLimits] = createSignal<UsageLimitsLike | null>(null)
    const [dayStats, setDayStats] = createSignal<SessionStatsLike | null>(null)
    const [monthStats, setMonthStats] = createSignal<SessionStatsLike | null>(null)
    const [gitByDir, setGitByDir] = createSignal<Record<string, RenderGit>>({})

    const sessionTicks = new Map<string, [() => number, (fn: (n: number) => number) => void]>()
    const speedMap = new Map<
      string,
      { lastMsgID: string; samples: Array<{ t: number; weight: number }>; speed: number; lastBump: number }
    >()
    const gitLastProbe = new Map<string, number>()
    const gitInFlight = new Set<string>()
    const MAX_SESSIONS = 50

    const getSessionTick = (sessionID: string) => {
      let pair = sessionTicks.get(sessionID)
      if (pair) {
        // Refresh LRU position so active older sessions are not evicted.
        sessionTicks.delete(sessionID)
        sessionTicks.set(sessionID, pair)
        return pair
      }
      if (sessionTicks.size >= MAX_SESSIONS) {
        const oldest = sessionTicks.keys().next().value
        if (oldest) {
          sessionTicks.delete(oldest)
          speedMap.delete(oldest)
        }
      }
      pair = createSignal(0)
      sessionTicks.set(sessionID, pair)
      return pair
    }

    const bumpSession = (sessionID?: string) => {
      if (!sessionID) {
        setGlobalTick((n) => n + 1)
        return
      }
      const pair = sessionTicks.get(sessionID)
      if (pair) pair[1]((n) => n + 1)
      else setGlobalTick((n) => n + 1)
    }

    const bumpAll = () => {
      setGlobalTick((n) => n + 1)
      for (const [, set] of sessionTicks.values()) set((n) => n + 1)
    }

    const refreshGit = (dir: string, force = false) => {
      if (!dir || gitInFlight.has(dir)) return
      const now = Date.now()
      const last = gitLastProbe.get(dir) ?? 0
      if (!force && now - last < (opts.gitRefreshMs ?? 15_000)) return
      gitLastProbe.set(dir, now)
      gitInFlight.add(dir)
      void probeGitStats(dir)
        .then((stats) => {
          if (stats) {
            setGitByDir((prev) => ({ ...prev, [dir]: stats }))
          }
        })
        .finally(() => {
          gitInFlight.delete(dir)
        })
    }

    let limitsLastFetch = 0
    const refreshUsageLimits = (force = false) => {
      const now = Date.now()
      if (!force && now - limitsLastFetch < 60_000) return
      limitsLastFetch = now
      try {
        const client = context.client as any
        const call =
          client?.experimental?.usage?.limits ??
          client?.usage?.limits ??
          client?.experimental?.usageLimits
        if (typeof call === "function") {
          void Promise.resolve(call({ location: context.location ?? context.data.location.default() }))
            .then((res: any) => {
              const data = res && typeof res === "object" && "data" in res ? res.data : res
              if (data && typeof data === "object") {
                setUsageLimits(data as UsageLimitsLike)
              }
            })
            .catch(() => {})
        }
      } catch {}
    }

    let statsLastFetch = 0
    let statsInFlight = false
    const refreshChannelStats = (force = false) => {
      const now = Date.now()
      if (statsInFlight || (!force && now - statsLastFetch < 30_000)) return
      const client = context.client as any
      const call = client?.experimental?.session?.stats ?? client?.session?.stats
      if (typeof call !== "function") return
      statsLastFetch = now
      statsInFlight = true

      const today = new Date(now)
      today.setHours(0, 0, 0, 0)
      const dayFrom = String(today.getTime())
      const monthFrom = String(now - 30 * 24 * 60 * 60 * 1000)

      const unwrap = (res: any): SessionStatsLike | null => {
        const data = res && typeof res === "object" && "data" in res ? res.data : res
        return data && typeof data === "object" ? (data as SessionStatsLike) : null
      }

      try {
        void Promise.all([
          Promise.resolve(call({ from: dayFrom, tools: "none" })).then(unwrap).catch(() => null),
          Promise.resolve(call({ from: monthFrom, tools: "none" })).then(unwrap).catch(() => null),
        ])
          .then(([d, m]) => {
            if (d) setDayStats(d)
            if (m) setMonthStats(m)
          })
          .finally(() => {
            statsInFlight = false
          })
      } catch {
        statsInFlight = false
      }
    }

    const syncedLocs = new Set<string>()
    const syncLocationOnce = (loc: any) => {
      const key = loc?.directory ? `${loc.directory}::${loc.workspaceID ?? ""}` : "__default__"
      if (syncedLocs.has(key)) return
      syncedLocs.add(key)
      try {
        void context.data.location.model.sync(loc).then(bumpAll).catch(() => {})
        void context.data.location.provider.sync(loc).then(bumpAll).catch(() => {})
        void context.data.location.integration.sync(loc).then(bumpAll).catch(() => {})
        void context.data.location.vcs.sync(loc).then(bumpAll).catch(() => {})
        void context.data.location.mcp.server.sync(loc).then(bumpAll).catch(() => {})
      } catch {}
      if (loc?.directory) refreshGit(loc.directory, true)
    }

    const defaultLoc = context.location ?? context.data.location.default()
    syncLocationOnce(defaultLoc)
    refreshUsageLimits(true)
    refreshChannelStats(true)

    const onResize = () => {
      const next = readTerminalWidth(context)
      if (next !== termWidth()) setTermWidth(next)
    }
    process.stdout.on?.("resize", onResize)

    const recordDelta = (event: any) => {
      const sid = event?.data?.sessionID
      const delta = event?.data?.delta ?? event?.data?.text ?? ""
      if (!sid || typeof delta !== "string" || !delta) return
      let weight = 0
      for (let i = 0; i < delta.length; i++) {
        weight += delta.charCodeAt(i) > 0x2e80 ? 0.8 : 0.25
      }
      const now = Date.now()
      const msgID = String(event?.data?.assistantMessageID ?? event?.data?.messageID ?? "")
      let entry = speedMap.get(sid)
      if (!entry) {
        entry = { lastMsgID: msgID, samples: [], speed: 0, lastBump: 0 }
        speedMap.set(sid, entry)
      } else if (msgID) {
        if (entry.lastMsgID && entry.lastMsgID !== msgID) {
          // Keep previous speed until the new step accumulates enough samples
          entry.samples = []
        }
        entry.lastMsgID = msgID
      }
      entry.samples.push({ t: now, weight })
      const cutoff = now - 5000
      while (entry.samples.length && entry.samples[0].t < cutoff) entry.samples.shift()
      if (entry.samples.length >= 2) {
        const span = (entry.samples[entry.samples.length - 1].t - entry.samples[0].t) / 1000
        if (span > 0.15) {
          const totalWeight = entry.samples.reduce((sum, x) => sum + x.weight, 0)
          const rate = totalWeight / span
          if (Number.isFinite(rate) && rate >= 0.05 && rate <= 2000) {
            entry.speed = rate
            if (now - entry.lastBump >= 150) {
              entry.lastBump = now
              bumpSession(sid)
            }
          }
        }
      }
    }

    const resetSamplesOnly = (sid?: string) => {
      if (!sid) return
      const entry = speedMap.get(sid)
      if (entry) entry.samples = []
    }

    const resetSessionSpeed = (sid?: string) => {
      if (!sid) return
      const entry = speedMap.get(sid)
      if (entry) {
        entry.samples = []
        entry.speed = 0
      }
    }

    const unsubs = [
      context.data.on("session.text.delta", recordDelta),
      context.data.on("session.reasoning.delta" as any, recordDelta),
      context.data.on("session.tool.input.delta" as any, recordDelta),
      context.data.on("session.execution.started", (e: any) => {
        resetSamplesOnly(e?.data?.sessionID)
        bumpSession(e?.data?.sessionID)
      }),
      context.data.on("session.step.ended", (e: any) => {
        resetSamplesOnly(e?.data?.sessionID)
        bumpSession(e?.data?.sessionID)
      }),
      context.data.on("session.execution.succeeded", (e: any) => {
        const sid = e?.data?.sessionID
        resetSessionSpeed(sid)
        bumpSession(sid)
        let dir = defaultLoc?.directory
        if (sid) {
          try {
            dir = (context.data.session.get(sid) as any)?.location?.directory ?? dir
          } catch {}
        }
        if (dir) refreshGit(dir, true)
        refreshUsageLimits(false)
        refreshChannelStats(false)
      }),
      context.data.on("session.execution.failed", (e: any) => {
        resetSessionSpeed(e?.data?.sessionID)
        bumpSession(e?.data?.sessionID)
      }),
      context.data.on("session.execution.interrupted", (e: any) => {
        resetSessionSpeed(e?.data?.sessionID)
        bumpSession(e?.data?.sessionID)
      }),
      context.data.on("session.usage.recorded", (e: any) => bumpSession(e?.data?.sessionID)),
      context.data.on("session.message.content.updated", (e: any) => bumpSession(e?.data?.sessionID)),
      context.data.on("session.model.selected", (e: any) => {
        resetSessionSpeed(e?.data?.sessionID)
        bumpSession(e?.data?.sessionID)
      }),
      context.data.on("session.agent.selected", (e: any) => bumpSession(e?.data?.sessionID)),
      context.data.on("session.renamed", (e: any) => bumpSession(e?.data?.sessionID)),
      context.data.on("permission.asked", (e: any) => bumpSession(e?.data?.sessionID)),
      context.data.on("permission.replied", (e: any) => bumpSession(e?.data?.sessionID)),
      context.data.on("form.created", (e: any) => bumpSession(e?.data?.form?.sessionID ?? e?.data?.sessionID)),
      context.data.on("form.replied", (e: any) => bumpSession(e?.data?.sessionID)),
      context.data.on("form.cancelled", (e: any) => bumpSession(e?.data?.sessionID)),
      context.data.on("vcs.branch.updated", () => {
        const dir = (context.location ?? context.data.location.default())?.directory
        if (dir) refreshGit(dir, true)
        bumpAll()
      }),
      context.data.on("mcp.status.changed", bumpAll),
      context.data.on("shell.created", bumpAll),
      context.data.on("shell.exited", bumpAll),
      context.data.on("shell.deleted", bumpAll),
      context.data.on("experimental.job.updated" as any, bumpAll),
      context.data.on("session.created", bumpAll),
      context.data.on("session.deleted", (e: any) => {
        const sid = e?.data?.sessionID ?? e?.data?.id
        if (sid) {
          sessionTicks.delete(sid)
          speedMap.delete(sid)
        }
        bumpAll()
      }),
      context.data.on("model.updated", bumpAll),
      context.data.on("provider.updated", bumpAll),
      context.data.on("integration.updated", bumpAll),
      context.data.on("credential.switched", bumpAll),
    ]

    function computeFooter(sessionID: string | undefined, nowTs: number) {
      globalTick()
      if (sessionID) {
        const [readTick] = getSessionTick(sessionID)
        readTick()
      }

      const ses = (sessionID ? context.data.session.get(sessionID) : undefined) as
        | {
            title?: string
            location?: { directory?: string; workspaceID?: string }
            model?: ModelRef
            tokens?: TokenBag
            agent?: string | { name?: string }
          }
        | undefined

      const loc = ses?.location ?? context.location ?? context.data.location.default()
      const candidateLocs = [ses?.location, context.location, context.data.location.default()].filter(Boolean)

      const firstNonEmpty = <T,>(getter: (l: any) => T[] | undefined): T[] => {
        try {
          for (const l of candidateLocs) {
            const list = getter(l)
            if (Array.isArray(list) && list.length > 0) return list
          }
        } catch {}
        return []
      }

      const modelCatalog = firstNonEmpty((l) => context.data.location.model.list(l) as ModelCatalogEntry[] | undefined)
      const providers = firstNonEmpty((l) => context.data.location.provider.list(l) as ProviderEntry[] | undefined)
      const integrations = firstNonEmpty(
        (l) => context.data.location.integration.list(l) as IntegrationEntry[] | undefined,
      )
      const mcpServers = firstNonEmpty((l) => context.data.location.mcp.server.list(l) as McpServerLike[] | undefined)

      let vcsBranch: string | undefined
      try {
        for (const l of candidateLocs) {
          const b = context.data.location.vcs.info(l)?.branch?.current
          if (b) {
            vcsBranch = b
            break
          }
        }
      } catch {}

      let messages: AssistantMessageLike[] = []
      let costUSD = 0
      if (sessionID) {
        try {
          messages = (context.data.session.message.list(sessionID) ?? []) as AssistantMessageLike[]
        } catch {}
        try {
          costUSD = context.data.session.cost(sessionID) ?? 0
        } catch {}
      }

      let runningSubagents = 0
      let pendingApprovals = 0
      const familySet = new Set<string>()
      if (sessionID) {
        familySet.add(sessionID)
        try {
          const family = context.data.session.family(sessionID) ?? [sessionID]
          for (const fid of family) {
            familySet.add(fid)
            if (fid !== sessionID && isRunningStatus(context.data.session.status(fid))) {
              runningSubagents++
            }
            pendingApprovals += (context.data.session.permission.list(fid) ?? []).length
            pendingApprovals += (context.data.session.form.list(fid, loc) ?? []).length
          }
        } catch {}
      }

      let runningShells = 0
      try {
        const shells = context.data.shell.list(loc) ?? []
        for (const sh of shells as any[]) {
          if (isLiveShell(sh, sessionID ? familySet : null)) runningShells++
        }
      } catch {}

      let runningScripts = 0
      try {
        const jobs = (context.data as any)?.job?.list?.() ?? []
        for (const job of jobs as any[]) {
          if (!job || job.kind !== "codemode" || job.status !== "running") continue
          const jSid = job.sessionID ?? job.metadata?.sessionID
          if (!jSid || !sessionID || familySet.has(String(jSid))) runningScripts++
        }
      } catch {}

      const rawAgent = ses?.agent
      const agentName = typeof rawAgent === "string" ? rawAgent : rawAgent?.name
      const rawWs = (loc as { workspaceID?: string } | undefined)?.workspaceID
      const worktree = rawWs && !/^[0-9a-f-]{32,36}$/i.test(rawWs) ? rawWs : undefined
      const dir = loc?.directory ?? process.cwd()

      const { fields, badges } = collectOpenCodeFields({
        directory: dir,
        worktree,
        sessionID,
        sessionTitle: ses?.title,
        agentName,
        version: context.app.version,
        nowTs,
        sessionModel: ses?.model,
        selectedModel: context.ui.model.current() as ModelRef | undefined,
        sessionTokens: ses?.tokens,
        messages,
        modelCatalog,
        providers,
        integrations,
        costUSD,
        streamingSpeedTPS: sessionID ? speedMap.get(sessionID)?.speed : undefined,
        mcpServers,
        usageLimits: usageLimits(),
        dayStats: dayStats(),
        monthStats: monthStats(),
        runningSubagents,
        runningShells,
        runningScripts,
        pendingApprovals,
        cacheDir,
        enableAntigravityQuota: opts.antigravityQuota,
      })

      const probedGit = gitByDir()[dir]
      const cachedGit = probedGit ?? readGitCache(cacheDir, dir) ?? {}
      const git: RenderGit = {
        ...cachedGit,
        branch: vcsBranch || cachedGit.branch,
      }

      const width = boxWidth() ?? termWidth()
      let childShortcut = ""
      try {
        childShortcut = context.keymap.shortcuts("session.child.first")[0] ?? ""
      } catch {}
      const leftItemsWidth =
        (badges.runningJobs > 0 && childShortcut ? childShortcut.length + 1 : 0) +
        (badges.runningSubagents > 0 ? pluralLabel(badges.runningSubagents, "subagent").length + 3 : 0) +
        (badges.runningShells > 0 ? pluralLabel(badges.runningShells, "shell").length + 3 : 0) +
        (badges.runningScripts > 0 ? pluralLabel(badges.runningScripts, "script").length + 3 : 0) +
        (badges.pendingApprovals > 0 ? String(badges.pendingApprovals).length + 4 : 0) +
        (badges.mcpIssues > 0 ? String(badges.mcpIssues).length + 6 : 0)
      const leftReserve = leftItemsWidth > 0 ? leftItemsWidth + 1 : 0

      // Line 1 uses full width; line 2 reserves space when clickable live controls are shown on the left.
      const line1Layout = buildLayout(fields, width, git, {}, {
        haikitAccount: process.env.HAIKIT_ACCOUNT,
        haikitAccountMultiplier: process.env.HAIKIT_ACCOUNT_MULTIPLIER,
      })
      const line2Avail = width - leftReserve
      const line2Text =
        leftReserve > 0
          ? line2Avail < 20
            ? ""
            : buildLayout(fields, line2Avail, git, {}, {
                haikitAccount: process.env.HAIKIT_ACCOUNT,
                haikitAccountMultiplier: process.env.HAIKIT_ACCOUNT_MULTIPLIER,
              }).line2
          : line1Layout.line2

      return {
        layout: { ...line1Layout, line2: line2Text },
        badges,
        childShortcut,
        dir,
      }
    }

    function ClickableBadge(props: { label: string; color: ColorInput; onClick: () => void }) {
      const [hovered, setHovered] = createSignal(false)
      return (
        <box
          onMouseOver={() => setHovered(true)}
          onMouseOut={() => setHovered(false)}
          onMouseUp={() => {
            if ((context.renderer as any)?.getSelection?.()?.getSelectedText?.()) return
            try {
              props.onClick()
            } catch {}
          }}
        >
          <text fg={hovered() ? context.theme.text.base : props.color} wrapMode="none">
            {props.label}
          </text>
        </box>
      )
    }

    function FooterBar(props: { sessionID?: string }) {
      const [nowTs, setNowTs] = createSignal(Date.now())

      createEffect(() => {
        const sid = props.sessionID
        if (sid) {
          const [readTick] = getSessionTick(sid)
          readTick()
          try {
            const ses = context.data.session.get(sid) as { location?: { directory?: string } } | undefined
            if (ses?.location) syncLocationOnce(ses.location)
            const dir = ses?.location?.directory
            if (dir) refreshGit(dir, false)
          } catch {}
        }
      })

      const state = createMemo(() => computeFooter(props.sessionID, nowTs()))
      const isStreaming = createMemo(() => state().badges.isStreaming)
      const hasLeftControls = createMemo(() => {
        const b = state().badges
        return b.runningJobs > 0 || b.pendingApprovals > 0 || b.mcpIssues > 0
      })

      createEffect(() => {
        if (!isStreaming()) return
        setNowTs(Date.now())
        const timer = setInterval(() => setNowTs(Date.now()), 1000)
        ;(timer as unknown as { unref?: () => void }).unref?.()
        onCleanup(() => clearInterval(timer))
      })

      return (
        <box
          flexDirection="column"
          width="100%"
          paddingLeft={1}
          paddingRight={1}
          onSizeChange={function (this: { width?: number }) {
            const w = Math.floor(this?.width ?? 0)
            if (w >= 12) {
              const inner = Math.max(12, w - 3)
              if (inner !== boxWidth()) {
                queueMicrotask(() => setBoxWidth(inner))
              }
            }
          }}
        >
          <box flexDirection="row" justifyContent="space-between" width="100%" gap={1}>
            <text fg={context.theme.text.base} wrapMode="none">{state().layout.line1Left}</text>
            <Show when={state().layout.line1Right.length > 0}>
              <text fg={usageColor(context.theme, state().layout.usedPct)} wrapMode="none">
                {state().layout.line1Right}
              </text>
            </Show>
          </box>
          <box
            flexDirection="row"
            justifyContent={hasLeftControls() ? "space-between" : "flex-end"}
            width="100%"
            gap={1}
          >
            <Show when={hasLeftControls()}>
              <box flexDirection="row" gap={1}>
                <Show when={state().badges.runningJobs > 0 && state().childShortcut.length > 0}>
                  <text fg={context.theme.text.muted} wrapMode="none">{state().childShortcut}</text>
                </Show>
                <Show when={state().badges.runningSubagents > 0}>
                  <ClickableBadge
                    label={pluralLabel(state().badges.runningSubagents, "subagent")}
                    color={context.theme.text.feedback.info.base}
                    onClick={() => context.keymap.dispatch("session.child.first", "subagents")}
                  />
                </Show>
                <Show when={state().badges.runningShells > 0}>
                  <ClickableBadge
                    label={pluralLabel(state().badges.runningShells, "shell")}
                    color={context.theme.text.feedback.info.base}
                    onClick={() => context.keymap.dispatch("session.child.first", "shell")}
                  />
                </Show>
                <Show when={state().badges.runningScripts > 0}>
                  <ClickableBadge
                    label={pluralLabel(state().badges.runningScripts, "script")}
                    color={context.theme.text.feedback.info.base}
                    onClick={() => context.keymap.dispatch("session.child.first", "scripts")}
                  />
                </Show>
                <Show when={state().badges.pendingApprovals > 0}>
                  <text fg={context.theme.text.feedback.warning.base} wrapMode="none">
                    {`⚠${state().badges.pendingApprovals}`}
                  </text>
                </Show>
                <Show when={state().badges.mcpIssues > 0}>
                  <ClickableBadge
                    label={`MCP!${state().badges.mcpIssues}`}
                    color={context.theme.text.feedback.error.base}
                    onClick={() => context.keymap.dispatch("mcp.list")}
                  />
                </Show>
              </box>
            </Show>
            <Show when={state().layout.line2.length > 0}>
              <text fg={context.theme.text.muted} wrapMode="none">{state().layout.line2}</text>
            </Show>
          </box>
        </box>
      )
    }

    const slotUnsubs: Array<() => void> = []
    slotUnsubs.push(
      context.ui.slot(
        makeSlotClaim(placement, "prompt.footer", (props: { sessionID?: string }) => {
          const activeSessionID = () => {
            if (props?.sessionID) return props.sessionID
            try {
              const route = context.ui.router.current()
              return route?.type === "session" ? route.sessionID : undefined
            } catch {
              return undefined
            }
          }
          return <FooterBar sessionID={activeSessionID()} />
        }),
      ),
    )

    if (opts.homeFooter !== false) {
      slotUnsubs.push(
        context.ui.slot(
          makeSlotClaim(placement, "home.footer", () => <FooterBar />),
        ),
      )
    }

    return () => {
      process.stdout.off?.("resize", onResize)
      for (const unsub of slotUnsubs) {
        if (typeof unsub === "function") unsub()
      }
      for (const unsub of unsubs) {
        if (typeof unsub === "function") unsub()
      }
      speedMap.clear()
      sessionTicks.clear()
      gitLastProbe.clear()
      gitInFlight.clear()
      syncedLocs.clear()
    }
  },
})
