import { fileURLToPath } from "node:url";
import type { StorybookConfig } from "@storybook/react-vite";

const config: StorybookConfig = {
  framework: {
    name: "@storybook/react-vite",
    options: {
      builder: {
        viteConfigPath: fileURLToPath(new URL("../site/vite.storybook.config.ts", import.meta.url)),
      },
    },
  },
  stories: ["../site/stories/*.stories.tsx"],
  features: { docgenServer: false },
  typescript: { reactDocgen: false },
};

export default config;
