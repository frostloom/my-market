<script setup lang="ts">
/**
 * The gate every screen sits behind.
 *
 * <p>Each app's pages read the API on mount, so mounting one with no bearer
 * renders its own "empty" state: a signed-out buyer is told the cart is empty,
 * an operator without a session is told the queue is clear. The gate asks the
 * session first, and mounts the page only when there is a bearer.
 *
 * <p>It is a component rather than a router guard because the apps have no
 * router: a hash and a few screens. It wraps the shell, so every route is
 * covered by construction.
 *
 * <p>A build with no identity provider configured says so. A login button that
 * navigates nowhere would be worse than the sentence: the reader would keep
 * pressing it.
 */
import { computed, ref } from 'vue'

/** What the gate needs from the app's session; see `bootSession`. */
export interface GateSession {
  isSignedIn(): boolean
  accessToken(): string | null
}

const props = defineProps<{
  /** The booted session; the gate only reads it. */
  app: {
    configured: boolean
    registrationOpen: boolean
    session: GateSession
    signIn(): Promise<void>
    register(): Promise<void>
    signOut(): void
  }
  /** A callback failure the entry point caught, shown above the login. */
  resumeError: string | null
}>()

const busy = ref(false)
const signedIn = computed(() => props.app.session.isSignedIn())

async function signIn() {
  busy.value = true
  try {
    await props.app.signIn()
  } finally {
    // The navigation to the provider usually unloads the page first; the reset
    // is for a provider that refused before navigating.
    busy.value = false
  }
}

async function register() {
  busy.value = true
  try {
    await props.app.register()
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <slot v-if="signedIn" />

  <div v-else class="gate">
    <div class="gate__card">
      <p class="gate__brand" aria-hidden="true">商城</p>
      <h1 class="gate__title">请先登录</h1>

      <p v-if="!app.configured" class="gate__hint" data-test="login-unconfigured">
        本构建没有配置身份提供方（VITE_OIDC_ISSUER），无法登录。
      </p>

      <template v-else>
        <p v-if="resumeError" class="gate__error" data-test="login-error">{{ resumeError }}</p>
        <p v-else class="gate__hint">
          登录后即可查看购物车、订单与优惠券。
        </p>
        <button type="button" class="gate__button" data-test="login" :disabled="busy" @click="signIn">
          使用统一账号登录
        </button>
        <button
          v-if="app.registrationOpen"
          type="button"
          class="gate__button gate__button--secondary"
          data-test="register"
          :disabled="busy"
          @click="register"
        >
          注册新账号
        </button>
      </template>
    </div>
  </div>

  <button
    v-if="signedIn"
    type="button"
    class="gate__signout"
    data-test="sign-out"
    @click="app.signOut()"
  >
    退出登录
  </button>
</template>

<style scoped>
.gate {
  display: grid;
  place-items: center;
  min-height: 70vh;
  padding: 2rem 1.5rem;
}

.gate__card {
  width: min(26rem, 100%);
  padding: 2rem;
  border: 1px solid var(--brand-line, #f0d6c8);
  border-radius: var(--radius, 12px);
  background: var(--surface, #fff);
  box-shadow: 0 12px 32px rgb(0 0 0 / 6%);
  text-align: center;
}

.gate__brand {
  display: inline-grid;
  place-items: center;
  width: 44px;
  height: 44px;
  margin: 0 auto 1rem;
  border-radius: 50%;
  background: var(--brand, #e8552d);
  color: #fff;
  font-size: 20px;
  font-weight: 700;
}

.gate__title {
  margin: 0 0 0.6rem;
  font-size: 19px;
}

.gate__hint {
  margin: 0 0 1.25rem;
  color: var(--ink-3, #8a8177);
  font-size: 13px;
  line-height: 1.6;
}

.gate__error {
  margin: 0 0 1.25rem;
  color: var(--danger, #b3261e);
  font-size: 13px;
  line-height: 1.6;
}

.gate__button {
  width: 100%;
  padding: 0.7rem 1rem;
  border: 0;
  border-radius: var(--radius-sm, 8px);
  background: var(--brand, #e8552d);
  color: #fff;
  font-size: 14px;
  font-weight: 600;
  cursor: pointer;
}

.gate__button:disabled {
  opacity: 0.6;
  cursor: progress;
}

/* Beside the login, not equal to it: most visitors already have an account,
   and the new buyer is the one who has to read the second button. */
.gate__button--secondary {
  margin-top: 0.6rem;
  background: transparent;
  color: var(--brand, #e8552d);
  border: 1px solid var(--brand-line, #f0d6c8);
}

.gate__signout {
  position: fixed;
  right: 1.5rem;
  bottom: 1.5rem;
  z-index: 30;
  padding: 0.4rem 0.8rem;
  border: 1px solid var(--brand-line, #f0d6c8);
  border-radius: 999px;
  background: var(--surface, #fff);
  color: var(--ink-2, #5c544c);
  font-size: 12px;
  cursor: pointer;
}
</style>
