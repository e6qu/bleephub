import type { Preview } from "@storybook/react-vite";
import "../site/product.css";
import "../site/stories/stories.css";

const preview: Preview = {
  parameters: {
    options: { storySort: { order: ["Design language", "Controls", "Feedback"] } },
    layout: "padded",
  },
};

export default preview;
