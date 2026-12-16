import { useState } from "react";
import type { Meta, StoryObj } from "@storybook/react-vite";
import { Button, DialogActions, FormLabel, Modal, StateLabel } from "../../src/components/ui.js";

const meta = { title: "Controls", component: Button } satisfies Meta<typeof Button>;
export default meta;

export const Buttons: StoryObj<typeof meta> = {
  args: { children: "Create issue", variant: "primary" },
  argTypes: {
    variant: { control: "select", options: ["primary", "secondary", "ghost", "danger"] },
    size: { control: "select", options: ["sm", "md"] },
    disabled: { control: "boolean" },
    children: { control: "text" },
  },
  render: (args) => (
    <section className="story-notes">
      <h1>Buttons</h1>
      <p>Give the primary action a verb. Use quieter buttons for related actions.</p>
      <div className="story-row"><Button {...args} /><Button variant="secondary">Preview</Button><Button variant="ghost">Cancel</Button><Button variant="danger">Delete</Button></div>
    </section>
  ),
};

function IssueDialog() {
  const [open, setOpen] = useState(false);
  const [title, setTitle] = useState("");
  const [saved, setSaved] = useState("");
  return (
    <section className="story-notes">
      <h1>Modal dialog</h1>
      <p>Keep focus on the task. Escape dismisses the modal and returns focus to the opener.</p>
      <Button variant="primary" onClick={() => setOpen(true)}>New issue</Button>
      {saved && <p role="status"><StateLabel state="open">Open</StateLabel> {saved}</p>}
      {open && <Modal title="New issue" onClose={() => setOpen(false)}>
        <form onSubmit={(event) => {
          event.preventDefault();
          if (!title.trim()) return;
          setSaved(title.trim());
          setTitle("");
          setOpen(false);
        }}>
          <FormLabel id="story-issue-title">Title</FormLabel>
          <input id="story-issue-title" value={title} onChange={(event) => setTitle(event.target.value)} />
          <DialogActions>
            <Button type="button" onClick={() => setOpen(false)}>Cancel</Button>
            <Button type="submit" variant="primary" disabled={!title.trim()}>Create issue</Button>
          </DialogActions>
        </form>
      </Modal>}
    </section>
  );
}

export const Dialog: StoryObj = { render: () => <IssueDialog /> };
