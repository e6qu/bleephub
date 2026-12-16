import type { Meta, StoryObj } from "@storybook/react-vite";
import { InlineError, Spinner, StatusBadge } from "@bleephub/ui-core/components";
import { Box, Button, Blankslate } from "../../src/components/ui.js";

const meta = { title: "Feedback" } satisfies Meta;
export default meta;

export const States: StoryObj<typeof meta> = {
  render: () => (
    <article className="story-notes">
      <h1>Status and feedback</h1>
      <div className="story-row">
        {["queued", "in_progress", "success", "failure", "cancelled"].map((status) => <StatusBadge key={status} status={status} />)}
      </div>
      <Box header="Workflow runs"><Spinner label="Loading workflow runs" /></Box>
      <Box><Blankslate title="No workflow runs">Runs appear here after a workflow starts.</Blankslate></Box>
      <InlineError inline title="Could not load workflow runs" detail="The connection timed out." action={<Button>Retry</Button>} />
    </article>
  ),
};
