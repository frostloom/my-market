import { resolve } from 'node:path'

/**
 * Which pages a build contains.
 *
 * <p>The browser-acceptance page accepts a bearer from a text field so a test
 * can drive the real modules against a real API. That is a test tool: a
 * production bundle that ships a page accepting tokens from an input is a
 * credential-phishing surface with no product use. It is therefore an entry
 * only when the build explicitly asks for it (`VITE_BROWSER_HARNESS=1`); the
 * dev server still serves the file, which is where the Playwright suite runs it.
 *
 * <p>This lives outside `vite.config.ts` so its test can import it without
 * loading Vite (esbuild refuses to run under jsdom).
 */
export function harnessEnabled(env: Record<string, string | undefined>): boolean {
  return env.VITE_BROWSER_HARNESS === '1'
}

/** The build entries for one app, with the harness included only on request. */
export function rollupInput(root: string, env: Record<string, string | undefined>): Record<string, string> {
  const input: Record<string, string> = { main: resolve(root, 'index.html') }
  if (harnessEnabled(env)) {
    input.harness = resolve(root, 'browser-harness.html')
  }
  return input
}
