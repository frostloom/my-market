import { describe, expect, it } from 'vitest'
import { mount } from '@vue/test-utils'
import LoginGate from './LoginGate.vue'

/**
 * The gate every screen sits behind.
 *
 * <p>The failure this guards is the one that reads as a bug in the page: a
 * screen that mounts with no bearer and shows its own "empty" state, so a buyer
 * who is signed out is told their cart is empty rather than that they are not
 * signed in.
 */
function session(configured: boolean, signedIn: boolean, registrationOpen = configured) {
  const calls: string[] = []
  return {
    calls,
    configured,
    registrationOpen,
    session: {
      isSignedIn: () => signedIn,
      accessToken: () => (signedIn ? 'at' : null),
    },
    signIn: async () => {
      calls.push('signIn')
    },
    register: async () => {
      calls.push('register')
    },
    signOut: () => {
      calls.push('signOut')
    },
  }
}

describe('LoginGate', () => {
  it('offers a login instead of mounting the page when nobody is signed in', () => {
    const app = session(true, false)
    const wrapper = mount(LoginGate, {
      props: { app, resumeError: null },
      slots: { default: '<p data-test="page">页面</p>' },
    })

    expect(wrapper.find('[data-test="login"]').exists()).toBe(true)
    expect(wrapper.find('[data-test="page"]').exists()).toBe(false)
  })

  it('mounts the page once the session has a bearer', () => {
    const app = session(true, true)
    const wrapper = mount(LoginGate, {
      props: { app, resumeError: null },
      slots: { default: '<p data-test="page">页面</p>' },
    })

    expect(wrapper.find('[data-test="page"]').exists()).toBe(true)
    expect(wrapper.find('[data-test="login"]').exists()).toBe(false)
  })

  it('says why a build with no provider cannot sign anyone in, rather than offering a dead button', () => {
    const app = session(false, false)
    const wrapper = mount(LoginGate, {
      props: { app, resumeError: null },
      slots: { default: '<p data-test="page">页面</p>' },
    })

    expect(wrapper.find('[data-test="login-unconfigured"]').exists()).toBe(true)
    expect(wrapper.find('[data-test="login"]').exists()).toBe(false)
  })

  it('shows the refusal the provider sent, so a failed login is not a silent one', () => {
    const app = session(true, false)
    const wrapper = mount(LoginGate, {
      props: { app, resumeError: 'Code not valid' },
      slots: { default: '<p data-test="page">页面</p>' },
    })

    expect(wrapper.find('[data-test="login-error"]').text()).toContain('Code not valid')
  })

  it('asks the session to start a login when the button is pressed', async () => {
    const app = session(true, false)
    const wrapper = mount(LoginGate, {
      props: { app, resumeError: null },
      slots: { default: '<p data-test="page">页面</p>' },
    })

    await wrapper.find('[data-test="login"]').trigger('click')
    await Promise.resolve()

    expect(app.calls).toEqual(['signIn'])
  })

  it('offers a sign-out beside the page, so a shared machine can end the session', async () => {
    const app = session(true, true)
    const wrapper = mount(LoginGate, {
      props: { app, resumeError: null },
      slots: { default: '<p data-test="page">页面</p>' },
    })

    await wrapper.find('[data-test="sign-out"]').trigger('click')
    expect(app.calls).toEqual(['signOut'])
  })
})

describe('LoginGate registration', () => {
  it('offers registration beside the login, so a new buyer has a way in', () => {
    const app = session(true, false)
    const wrapper = mount(LoginGate, {
      props: { app, resumeError: null },
      slots: { default: '<p data-test="page">页面</p>' },
    })

    // Without this the only way a new account exists is an administrator
    // creating it in the Keycloak console.
    expect(wrapper.find('[data-test="register"]').exists()).toBe(true)
  })

  it('sends a new buyer to the provider registration page', async () => {
    const app = session(true, false)
    const wrapper = mount(LoginGate, {
      props: { app, resumeError: null },
      slots: { default: '<p data-test="page">页面</p>' },
    })

    await wrapper.find('[data-test="register"]').trigger('click')
    await Promise.resolve()

    expect(app.calls).toEqual(['register'])
  })

  it('does not offer registration when the build has no provider', () => {
    const app = session(false, false)
    const wrapper = mount(LoginGate, {
      props: { app, resumeError: null },
      slots: { default: '<p data-test="page">页面</p>' },
    })

    expect(wrapper.find('[data-test="register"]').exists()).toBe(false)
  })

  it('hides registration when the deployment keeps it closed, so the link is not a dead end', () => {
    // A realm with registrationAllowed off answers the link with the ordinary
    // login form; the buyer fills it in and only then learns they have no
    // account. The gate knows which realm it is talking to, so it asks.
    const app = session(true, false, false)
    const wrapper = mount(LoginGate, {
      props: { app, resumeError: null },
      slots: { default: '<p data-test="page">页面</p>' },
    })

    expect(wrapper.find('[data-test="login"]').exists()).toBe(true)
    expect(wrapper.find('[data-test="register"]').exists()).toBe(false)
  })
})
