import { execFile } from "node:child_process"
import { existsSync, readFileSync } from "node:fs"
import { homedir } from "node:os"
import { join } from "node:path"
import { calcUsed, type Quota, type RenderGit } from "./render.ts"

const OBS_MAX_AGE_MS = 2 * 60 * 60 * 1000 // 2 hours

export function defaultCacheDir(env: NodeJS.ProcessEnv = process.env): string {
  const root = env.AI_CACHE_HOME?.trim() || join(env.HOME || env.USERPROFILE || homedir(), ".cache")
  return join(root, "statusline")
}

function isSafeEmail(email: string): boolean {
  if (!email || !email.includes("@")) return false
  if (/[\/\\:*?"<>|]/.test(email) || email.includes("..")) return false
  for (let i = 0; i < email.length; i++) {
    const c = email.charCodeAt(i)
    if (c < 0x20 || c === 0x7f) return false
  }
  return true
}

export function readAntigravityObservation(
  cacheDir: string,
  email: string,
  nowMs: number = Date.now(),
): { quotas: Quota[]; planTier?: string } | null {
  if (!cacheDir || !isSafeEmail(email)) return null
  const filePath = join(cacheDir, "observations", "antigravity", `${email}.json`)
  let raw = ""
  try {
    raw = readFileSync(filePath, "utf8")
  } catch {
    return null
  }
  let doc: {
    captured_at?: string
    source?: string
    plan_tier?: string
    quota?: Record<string, { remaining_fraction?: number; reset_time?: string }>
  }
  try {
    doc = JSON.parse(raw)
  } catch {
    return null
  }
  if (doc.source && doc.source !== "statusline") return null
  if (doc.captured_at) {
    const capMs = Date.parse(doc.captured_at)
    if (!Number.isNaN(capMs) && nowMs - capMs > OBS_MAX_AGE_MS) {
      return null
    }
  }
  const q = doc.quota
  if (!q || typeof q !== "object") return null

  const parseReset = (bucket?: { reset_time?: string }): number | undefined => {
    if (!bucket?.reset_time) return undefined
    const ms = Date.parse(bucket.reset_time)
    return !Number.isNaN(ms) && ms > 0 ? ms : undefined
  }

  const quotas: Quota[] = []
  const addGroup = (label: string, h5Key: string, w7Key: string, prefix: string) => {
    let h5 = h5Key ? q[h5Key] : undefined
    let w7 = w7Key ? q[w7Key] : undefined
    if (prefix) {
      for (const [k, v] of Object.entries(q)) {
        if (!k.startsWith(prefix)) continue
        if (k.endsWith("-5h")) h5 = v
        else if (k.endsWith("-weekly")) w7 = v
      }
    }
    if (!h5 && !w7) return
    quotas.push({
      label,
      used5: calcUsed(h5?.remaining_fraction),
      used7: calcUsed(w7?.remaining_fraction),
      reset5Ms: parseReset(h5),
      reset7Ms: parseReset(w7),
    })
  }

  addGroup("P", "3p-5h", "3p-weekly", "")
  addGroup("G", "gemini-5h", "gemini-weekly", "")
  addGroup("Argon", "", "", "gemini-argon")

  if (quotas.length === 0) return null
  return { quotas, planTier: doc.plan_tier?.trim() || undefined }
}

export function locateGitRoot(dir: string): string {
  let cur = dir.replaceAll("\\", "/")
  while (cur && cur !== "/" && !(cur.length === 2 && cur[1] === ":")) {
    if (existsSync(`${cur}/.git`)) return cur
    const idx = cur.lastIndexOf("/")
    if (idx <= 0) return ""
    cur = cur.slice(0, idx)
  }
  return ""
}

function gitCacheKey(root: string): string {
  return root.replace(/[^a-zA-Z0-9]/g, "_")
}

export function readGitCache(cacheDir: string, dir: string): RenderGit | null {
  const root = locateGitRoot(dir)
  if (!root || !cacheDir) return null
  const p = join(cacheDir, "git", `${gitCacheKey(root)}.git.cache`)
  let raw = ""
  try {
    raw = readFileSync(p, "utf8").trim()
  } catch {
    return null
  }
  const parts = raw.split("\t")
  if (parts.length < 7) return null
  return {
    branch: parts[1] || "",
    dirty: Number.parseInt(parts[2], 10) || 0,
    ahead: Number.parseInt(parts[3], 10) || 0,
    behind: Number.parseInt(parts[4], 10) || 0,
    add: Number.parseInt(parts[5], 10) || 0,
    del: Number.parseInt(parts[6], 10) || 0,
  }
}

function execGit(cwd: string, args: string[], timeoutMs = 3000): Promise<string | null> {
  return new Promise((resolve) => {
    try {
      execFile("git", args, { cwd, timeout: timeoutMs, windowsHide: true }, (err, stdout) => {
        if (err) resolve(null)
        else resolve(stdout)
      })
    } catch {
      resolve(null)
    }
  })
}

export async function probeGitStats(dir: string): Promise<RenderGit | null> {
  const root = locateGitRoot(dir)
  if (!root) return null
  const [statusOut, diffOut] = await Promise.all([
    execGit(root, ["status", "--porcelain=v2", "--branch"]),
    execGit(root, ["diff", "--numstat", "HEAD"]),
  ])
  if (statusOut === null) return null

  let branch = ""
  let ahead = 0
  let behind = 0
  let dirty = 0
  for (const line of statusOut.split(/\r?\n/)) {
    if (!line) continue
    if (line.startsWith("# branch.head ")) {
      const b = line.slice("# branch.head ".length).trim()
      if (b && b !== "(detached)") branch = b
    } else if (line.startsWith("# branch.ab ")) {
      const m = line.match(/\+(\d+)\s+-(\d+)/)
      if (m) {
        ahead = Number.parseInt(m[1], 10) || 0
        behind = Number.parseInt(m[2], 10) || 0
      }
    } else if (!line.startsWith("#")) {
      dirty++
    }
  }

  let add = 0
  let del = 0
  if (diffOut) {
    for (const line of diffOut.split(/\r?\n/)) {
      const parts = line.split("\t")
      if (parts.length >= 2) {
        const a = Number.parseInt(parts[0], 10)
        const d = Number.parseInt(parts[1], 10)
        if (!Number.isNaN(a)) add += a
        if (!Number.isNaN(d)) del += d
      }
    }
  }

  return { branch, dirty, ahead, behind, add, del }
}
