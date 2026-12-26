import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { afterEach, describe, expect, it, vi } from "vitest";

import { DeleteFilesDialog } from "./DeleteFilesDialog";

function renderDialog(
  props: Partial<React.ComponentProps<typeof DeleteFilesDialog>> = {},
) {
  const onConfirm = vi.fn();
  const onClose = vi.fn();
  render(
    <MemoryRouter>
      <DeleteFilesDialog
        open
        onClose={onClose}
        scope="watched"
        count={3}
        bytes={1024}
        onConfirm={onConfirm}
        {...props}
      />
    </MemoryRouter>,
  );
  return { onConfirm, onClose };
}

describe("DeleteFilesDialog", () => {
  afterEach(() => {
    cleanup();
  });

  it("confirms on a single click with no hold gesture", () => {
    const { onConfirm } = renderDialog();
    fireEvent.click(screen.getByRole("button", { name: "Delete files" }));
    expect(onConfirm).toHaveBeenCalledTimes(1);
  });

  it("disables both actions and shows progress while pending", () => {
    renderDialog({ pending: true });
    const cancel = screen.getByRole("button", { name: "Cancel" }) as HTMLButtonElement;
    const confirm = screen.getByRole("button", {
      name: "Deleting...",
    }) as HTMLButtonElement;
    expect(cancel.disabled).toBe(true);
    expect(confirm.disabled).toBe(true);
  });

  it("announces errors with the shake animation", () => {
    renderDialog({ error: "Could not delete files." });
    const alert = screen.getByRole("alert");
    expect(alert.textContent).toBe("Could not delete files.");
    expect(alert.className).toContain("cf-shake");
  });
});
