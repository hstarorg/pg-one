import tailwindcss from "@tailwindcss/vite";
import react from "@vitejs/plugin-react";
import { defineConfig, loadEnv } from "vite";

export default defineConfig(({ mode }) => {
  const env = loadEnv(mode, ".", "PGONE_");

  return {
    plugins: [react(), tailwindcss()],
    resolve: {
      tsconfigPaths: true,
    },
    server: {
      host: "0.0.0.0",
      port: 5001,
      strictPort: true,
      proxy: {
        "/api": {
          target: env.PGONE_API_TARGET || "http://127.0.0.1:5000",
          changeOrigin: false,
        },
      },
    },
  };
});
