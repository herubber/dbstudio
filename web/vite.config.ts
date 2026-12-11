import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { defineConfig } from 'vite';
import react from '@vitejs/plugin-react';
import tailwindcss from '@tailwindcss/vite';

const __dirname = path.dirname(fileURLToPath(import.meta.url));

export default defineConfig({
  // 相对资源路径：同一份构建产物挂载在根路径或任意反代子路径下均免重编，且 100% 离线无 CDN
  base: './',
  plugins: [react(), tailwindcss()],
  resolve: {
    alias: {
      '@': path.resolve(__dirname, 'src'),
    },
  },
  build: {
    // 信创与国产浏览器内核兼容红线（Chromium >= 90）
    target: 'chrome90',
    sourcemap: false,
    rollupOptions: {
      output: {
        manualChunks: {
          'vendor-react': ['react', 'react-dom', 'zustand', '@tanstack/react-query'],
          'vendor-codemirror': [
            'codemirror',
            '@codemirror/view',
            '@codemirror/state',
            '@codemirror/language',
            '@codemirror/lang-sql',
            '@codemirror/autocomplete',
            '@codemirror/commands',
            '@codemirror/search',
            '@lezer/highlight',
          ],
          'vendor-flow': ['@xyflow/react'],
          'vendor-ui': ['lucide-react', '@radix-ui/react-dialog', '@tanstack/react-virtual'],
        },
      },
    },
  },
  server: {
    port: 5173,
    proxy: {
      '/api': {
        target: 'http://127.0.0.1:8520',
        changeOrigin: true,
      },
      '/ws': {
        target: 'ws://127.0.0.1:8520',
        ws: true,
      },
    },
  },
});
