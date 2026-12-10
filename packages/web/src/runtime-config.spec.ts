import { describe, expect, it } from 'vitest'
import { resolveRuntimeConfig } from './runtime-config'

/**
 * Deployment configuration reaches a built page one of two ways.
 *
 * <p>`import.meta.env` is baked at build time, so a page built for
 * `127.0.0.1:8080` can never be deployed anywhere else without a rebuild. A
 * container image that has to be rebuilt per environment is the thing this
 * module removes: the image ships with `/config.js`, which the entrypoint writes
 * from the container's environment, and the page reads it at load.
 *
 * <p>The fallback matters: a page served by a dev server has no `/config.js`,
 * and a page whose config file failed to load must still boot rather than
 * render a blank screen.
 */
describe('resolveRuntimeConfig', () => {
  it('prefers the deployed config file over the build-time values', () => {
    const resolved = resolveRuntimeConfig(
      { VITE_OIDC_ISSUER: 'http://built-at-build-time' },
      { VITE_OIDC_ISSUER: 'https://id.example.com/realms/my-market' },
    )
    expect(resolved.VITE_OIDC_ISSUER).toBe('https://id.example.com/realms/my-market')
  })

  it('keeps a build-time value the deployment did not override', () => {
    const resolved = resolveRuntimeConfig(
      { VITE_OIDC_ISSUER: 'http://built', VITE_OIDC_CLIENT_ID: 'commerce-edge' },
      { VITE_OIDC_ISSUER: 'https://id.example.com/realms/my-market' },
    )
    expect(resolved.VITE_OIDC_CLIENT_ID).toBe('commerce-edge')
  })

  it('ignores an empty override, so an unset variable cannot blank a working build', () => {
    const resolved = resolveRuntimeConfig(
      { VITE_OIDC_ISSUER: 'http://built' },
      { VITE_OIDC_ISSUER: '' },
    )
    expect(resolved.VITE_OIDC_ISSUER).toBe('http://built')
  })

  it('ignores keys the page does not read, so a stray value is not passed through', () => {
    const resolved = resolveRuntimeConfig({}, { VITE_SECRET_SOMETHING: 'x' } as never)
    expect(resolved).not.toHaveProperty('VITE_SECRET_SOMETHING')
  })

  it('boots with nothing configured at all', () => {
    expect(resolveRuntimeConfig(undefined, undefined)).toEqual({})
  })
})
