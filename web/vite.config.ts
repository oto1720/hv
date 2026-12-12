import { defineConfig, loadEnv } from 'vite'
import react from '@vitejs/plugin-react'

// The dev proxy follows HV_ADDR, the same variable `hv serve` listens on.
export default defineConfig(({ mode }) => {
  const addr = loadEnv(mode, '.', 'HV_').HV_ADDR || '127.0.0.1:7878'
  return {
    plugins: [react()],
    server: {
      proxy: {
        '/api': {
          target: `http://${addr}`,
          // Node holds response headers until the first body byte, so through
          // the proxy an idle SSE stream would not open until the first delta
          // or the 15s ping. Flush once the proxy has copied the headers.
          configure: (proxy) =>
            proxy.on('proxyRes', (proxyRes, _req, res) => {
              if (proxyRes.headers['content-type']?.startsWith('text/event-stream')) queueMicrotask(() => res.flushHeaders())
            }),
        },
      },
    },
  }
})
