import { describe, expect, it } from 'vitest'
import { readdirSync, readFileSync, statSync } from 'node:fs'
import { join as joinPath, dirname, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'

/**
 * Plan 4 Task 7 Step 3: the two frontends must not copy the API client.
 *
 * <p>This is a source-level guard, not a behavioural one, because the defect it
 * prevents is a second copy drifting — and a copy that still works is exactly
 * the copy nobody notices. Before `packages/web` existed each app had its own
 * `join`/`request`/`ApiError`, and they had already diverged on 204 handling:
 * the customer copy returned undefined, the operations copy threw on a
 * successful DELETE.
 *
 * <p>Fails if either app declares its own `ApiError` class or its own
 * `request` function again, instead of importing them from the shared package.
 */

const HERE = dirname(fileURLToPath(import.meta.url))
const REPO = resolve(HERE, '../../..')

function sources(dir: string): string[] {
  const found: string[] = []
  for (const name of readdirSync(dir)) {
    const full = joinPath(dir, name)
    if (statSync(full).isDirectory()) {
      found.push(...sources(full))
    } else if (name.endsWith('.ts') && !name.endsWith('.spec.ts')) {
      found.push(full)
    }
  }
  return found
}

describe('the frontends do not own a second HTTP layer', () => {
  for (const app of ['customer-web', 'operations-web']) {
    it(`${app} imports the shared transport instead of declaring one`, () => {
      const files = sources(joinPath(REPO, 'apps', app, 'src'))
      expect(files.length).toBeGreaterThan(0)

      const offenders: string[] = []
      for (const file of files) {
        const body = readFileSync(file, 'utf8')
        if (/export class ApiError\b/.test(body)) {
          offenders.push(`${file}: declares its own ApiError`)
        }
        if (/^(export )?async function request\b/m.test(body)) {
          offenders.push(`${file}: declares its own request()`)
        }
      }
      expect(offenders).toEqual([])
    })
  }
})
