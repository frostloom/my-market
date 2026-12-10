import { execFileSync } from 'node:child_process'
import { existsSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { dirname, join } from 'node:path'

/** Where the minted token is written, and where the tests read it. */
export const TOKEN_FILE = join(tmpdir(), 'my-market-buyer-token')

/**
 * Mints the buyer's bearer once per run, so a suite that takes more than the
 * token's five-minute lifetime does not fail on an expired token halfway
 * through.
 *
 * It reuses the repository's own browser-flow token script: the realm disables
 * the password grant for the customer client on purpose, so the browser flow is
 * the only honest way to get a buyer token.
 *
 * The realm advertises its issuer as an in-cluster hostname, which the host
 * cannot resolve. `E2E_TOKEN_DOCKER=1` runs the same script inside a container
 * on the stack's network and mounts it read-only; the token is identical.
 *
 * The token is written to a private temp file (never to stdout, which the
 * reporter shows). When the inputs are missing the file is not written and the
 * tests skip rather than passing on a token that does not exist.
 */
export default function globalSetup() {
  // A token file from an earlier run would make this run look configured when
  // it is not, and its token is likely expired. Clear it first: the file then
  // exists only when this run minted it.
  const provided = process.env.E2E_BUYER_TOKEN ?? ''
  if (existsSync(TOKEN_FILE)) {
    rmSync(TOKEN_FILE)
  }
  const script = process.env.E2E_TOKEN_SCRIPT
  if (!script || !existsSync(script)) {
    return
  }
  // A stable path: Playwright's globalSetup runs in its own process, so the
  // tests cannot read process.env from here. They read this file instead.
  const out = TOKEN_FILE
  const env = {
    E2E_USER: process.env.E2E_USER ?? '',
    E2E_PASSWORD: process.env.E2E_PASSWORD ?? '',
    E2E_ISSUER: process.env.E2E_ISSUER ?? '',
    E2E_CLIENT_ID: process.env.E2E_CLIENT_ID ?? '',
    E2E_REDIRECT: process.env.E2E_REDIRECT ?? '',
  }
  try {
    let token: string
    if (process.env.E2E_TOKEN_DOCKER === '1') {
      const passArgs = Object.entries(env).flatMap(([key, value]) => ['-e', `${key}=${value}`])
      token = execFileSync(
        'docker',
        [
          'run', '--rm',
          '--network', process.env.E2E_TOKEN_NETWORK ?? 'my-market_default',
          ...passArgs,
          '-v', `${dirname(script)}:/token-src:ro`,
          'python:3.12-alpine',
          'python3', '-I', `/token-src/${script.split('/').pop()}`,
        ],
        { encoding: 'utf8', timeout: 120_000 },
      ).trim()
    } else {
      token = execFileSync('python3', ['-I', script], { encoding: 'utf8', timeout: 60_000, env }).trim()
    }
    if (token) {
      writeFileSync(out, token, { mode: 0o600 })
      process.env.E2E_BUYER_TOKEN = token
      return
    }
  } catch {
    // No usable credentials: the tests skip.
  }
  // A caller may pass a token directly instead of credentials.
  if (provided) {
    writeFileSync(out, provided, { mode: 0o600 })
    process.env.E2E_BUYER_TOKEN = provided
    return
  }
  if (existsSync(out)) {
    process.env.E2E_BUYER_TOKEN = readFileSync(out, 'utf8').trim()
  }
}
