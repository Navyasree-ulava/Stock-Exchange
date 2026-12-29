import react from '@vitejs/plugin-react'
import { defineConfig } from 'vite'

// While developing, run the Go server and "npm run dev" side by side.
export default defineConfig({
  plugins: [react()],
  // Inlined files would be blocked by the server's content security policy.
  build: { assetsInlineLimit: 0 },
  server: {
    proxy: {
      '/api': 'http://127.0.0.1:8080',
      '/ws': { target: 'ws://127.0.0.1:8080', ws: true },
    },
  },
})
