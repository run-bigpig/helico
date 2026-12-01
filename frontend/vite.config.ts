import react from '@vitejs/plugin-react'
import { defineConfig } from 'vitest/config'

export default defineConfig({
  base: './',
  plugins: [react()],
  build: { target: 'es2023' },
  test: {
    testTimeout: 15_000,
    include: ['src/**/*.test.{ts,tsx}', '../shared/**/*.test.ts', '../packages/protocol/src/**/*.test.ts']
  }
})
