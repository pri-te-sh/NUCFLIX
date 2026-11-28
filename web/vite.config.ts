import { defineConfig } from 'vite';
import react from '@vitejs/plugin-react';

// The app is served by iptv-proxy at /app/. In development the Vite server forwards the proxy's routes to an
// iptv-proxy running on this machine (NUCFLIX_PROXY), so the browser sees one origin, as in production.
const target = process.env.NUCFLIX_PROXY || 'http://127.0.0.1:47081';
const forward = { target, changeOrigin: false };

export default defineConfig({
  base: '/app/',
  plugins: [react()],
  build: { outDir: 'dist', sourcemap: false, chunkSizeWarningLimit: 1200 },
  server: {
    host: true,
    port: 5173,
    proxy: { '/api': forward, '/play': forward, '/_e': forward }
  }
});
