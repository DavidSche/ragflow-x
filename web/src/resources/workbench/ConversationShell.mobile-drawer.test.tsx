import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { useState } from "react";
import { beforeEach, describe, expect, it } from "vitest";
import { CoreAdminContext } from "ra-core";
import { ConversationShell } from "./ConversationShell";

// doc/398 — below `md` the conversation sidebar is a drawer, not a column.
//
// The layout class alone would be an untestable claim: jsdom performs no layout,
// so `max-md:hidden` proves nothing. What *is* testable is the behaviour the class
// exists to produce — the panel is reachable, it opens, it holds the same tree, and
// it goes away again when the caller says the choice was made. That last one is the
// part a CSS-only answer cannot do: a drawer left open covers the conversation the
// user just picked.

beforeEach(() => {
  // 面板现在按断点只挂一次（doc/398）：jsdom 的 innerWidth 决定这一棵挂在桌面列
  // 还是手机抽屉里，所以这个文件必须站在一个手机视口上。
  Object.defineProperty(window, "innerWidth", {
    writable: true,
    configurable: true,
    value: 390,
  });
});

function renderShell(props: {
  sidebarCloseToken?: number;
  sidebar?: boolean;
}) {
  return render(
    <CoreAdminContext>
      <ConversationShell
        messages={[]}
        sidebar={
          props.sidebar === false ? undefined : (
            <div>
              <button type="button">合同助手</button>
            </div>
          )
        }
        sidebarLabel="应用与会话"
        sidebarCloseToken={props.sidebarCloseToken ?? 0}
        input={<textarea aria-label="输入" />}
      />
    </CoreAdminContext>
  );
}

function Harness() {
  const [token, setToken] = useState(0);
  return (
    <CoreAdminContext>
      <ConversationShell
        messages={[]}
        sidebar={
          // The choice is made *inside* the drawer, exactly like a target or a
          // context in the conversation centre: that click is what moves the
          // token the shell watches.
          <div>
            <button type="button" onClick={() => setToken((value) => value + 1)}>
              选择完成
            </button>
          </div>
        }
        sidebarLabel="应用与会话"
        sidebarCloseToken={token}
        input={<textarea aria-label="输入" />}
      />
    </CoreAdminContext>
  );
}

describe("<ConversationShell /> phone sidebar drawer", () => {
  it("offers a 44px trigger labelled by the caller, and no trigger without a sidebar", () => {
    const { unmount } = renderShell({});
    const trigger = screen.getByTestId("conversation-sidebar-trigger");
    expect(trigger).toHaveTextContent("应用与会话");
    // The trigger is the only way into the panel on a phone, so it must be a
    // touch target, not a 20px icon button.
    expect(trigger.className).toContain("min-h-11");
    unmount();

    renderShell({ sidebar: false });
    expect(screen.queryByTestId("conversation-sidebar-trigger")).toBeNull();
  });

  it("keeps the drawer closed until it is asked for, then shows the same panel", async () => {
    renderShell({});
    expect(screen.queryByTestId("conversation-sidebar-drawer")).toBeNull();

    fireEvent.click(screen.getByTestId("conversation-sidebar-trigger"));

    const drawer = await screen.findByTestId("conversation-sidebar-drawer");
    expect(drawer).toBeInTheDocument();
    // The same tree, not a copy with different content: one sidebar definition
    // still feeds both the desktop column and the phone drawer.
    expect(drawer).toHaveTextContent("合同助手");
    // And it is mounted exactly once. Mounting both containers and hiding one with
    // CSS looks the same on screen and is not the same thing: the panel's own
    // fetches run twice, and `.first()` in a spec resolves the invisible copy
    // (doc/399).
    expect(screen.getAllByText("合同助手")).toHaveLength(1);
  });

  it("does not close when the selection changes on its own", async () => {
    // The centre selects targets by itself: the first accessible app, a restored
    // recent target, a bootstrapped session. None of that is a choice, and a drawer
    // that shut itself while being read is the reason the token is a token
    // (doc/398). A shell that watched the selection would close here.
    const { rerender } = render(
      <CoreAdminContext>
        <ConversationShell
          messages={[]}
          sidebar={<div><button type="button">合同助手</button></div>}
          sidebarLabel="应用与会话"
          sidebarCloseToken={0}
          input={<textarea aria-label="输入" />}
        />
      </CoreAdminContext>,
    );
    fireEvent.click(screen.getByTestId("conversation-sidebar-trigger"));
    await screen.findByTestId("conversation-sidebar-drawer");

    // The conversation re-renders with a target chosen for the user; the token is
    // untouched because nobody chose anything.
    rerender(
      <CoreAdminContext>
        <ConversationShell
          messages={[]}
          sidebar={<div><button type="button">合同助手（已选中）</button></div>}
          sidebarLabel="应用与会话"
          sidebarCloseToken={0}
          input={<textarea aria-label="输入" />}
        />
      </CoreAdminContext>,
    );
    expect(screen.getByTestId("conversation-sidebar-drawer")).toBeInTheDocument();
  });

  it("closes when the caller signals that the choice was made", async () => {
    render(<Harness />);
    fireEvent.click(screen.getByTestId("conversation-sidebar-trigger"));
    await screen.findByTestId("conversation-sidebar-drawer");

    fireEvent.click(screen.getByRole("button", { name: "选择完成" }));

    await waitFor(() => {
      expect(screen.queryByTestId("conversation-sidebar-drawer")).toBeNull();
    });
    // And the conversation is still there — a drawer that closed by unmounting the
    // shell would pass the assertion above and fail the user.
    expect(screen.getByLabelText("输入")).toBeInTheDocument();
  });
});
