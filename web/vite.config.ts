import { defineConfig } from 'vite'
import vue from '@vitejs/plugin-vue'

export default defineConfig({
  plugins: [vue()],
  server: {
    host: '127.0.0.1',
    proxy: {
      '/v1': { target: process.env.HOOKLANE_API_ORIGIN || 'http://127.0.0.1:8080' },
    },
  },
})
