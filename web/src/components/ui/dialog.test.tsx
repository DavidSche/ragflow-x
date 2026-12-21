import { render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { tZh } from "../../test/translate";
import { Dialog, DialogContent, DialogTitle } from "./dialog";

vi.mock("ra-core", () => ({
  useTranslate: () => tZh,
}));

describe("DialogContent", () => {
  it("bounds long dialogs to the viewport and scrolls their content", () => {
    render(
      <Dialog open>
        <DialogContent>
          <DialogTitle>标题</DialogTitle>
          内容
        </DialogContent>
      </Dialog>,
    );

    const dialog = screen.getByRole("dialog");
    expect(dialog.className).toContain("max-h-[calc(100dvh-2rem)]");
    expect(dialog.className).toContain("overflow-y-auto");
    expect(dialog.className).toContain("overscroll-contain");
  });
});
