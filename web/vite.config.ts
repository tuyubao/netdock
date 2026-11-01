import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'
import fs from 'node:fs'

const certPath = process.env.NETDOCK_DEV_TLS_CERT
const keyPath = process.env.NETDOCK_DEV_TLS_KEY

export default defineConfig({
  plugins: [react()],
  server: {
    https: certPath && keyPath ? { cert: fs.readFileSync(certPath), key: fs.readFileSync(keyPath) } : undefined,
    proxy: { '/api': 'http://127.0.0.1:18081', '/health': 'http://127.0.0.1:18081' },
  },
})
