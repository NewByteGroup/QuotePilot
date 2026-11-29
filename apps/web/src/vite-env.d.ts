/// <reference types="vite/client" />

interface ImportMetaEnv {
  readonly VITE_API_BASE_URL?: string
  readonly VITE_API_MOCK?: 'true' | 'false'
  readonly VITE_CORE_API_MOCK?: 'true' | 'false'
}
