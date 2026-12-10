/// <reference types="vite/client" />

// Single-file components are typed by vue-tsc / the Vue plugin; the shared
// package's own `tsc --noEmit` needs to know the module shape exists.
declare module '*.vue' {
  import type { DefineComponent } from 'vue'
  const component: DefineComponent<Record<string, unknown>, Record<string, unknown>, unknown>
  export default component
}
