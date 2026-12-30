import { render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { RolePermissionHint } from "./RolePermissionHint";

vi.mock("ra-core", () => ({
  useTranslate: () => (key: string) => key,
}));

describe("RolePermissionHint", () => {
  it("hides the empty-permission banner when an editable role has permission rows", () => {
    // Regression: an editable custom role with saved rows showed "no
    // permissions configured" above a matrix full of "allow" cells.
    const { container } = render(
      <RolePermissionHint builtin={false} writable={true} permissionCount={6} />,
    );
    expect(container).toBeEmptyDOMElement();
    expect(screen.queryByText("roles.no_permissions")).not.toBeInTheDocument();
  });

  it("shows the empty-permission banner when an editable role has no rows", () => {
    render(<RolePermissionHint builtin={false} writable={true} permissionCount={0} />);
    expect(screen.getByText("roles.no_permissions")).toBeInTheDocument();
  });

  it("keeps the builtin note even when the builtin role has rows", () => {
    render(<RolePermissionHint builtin={true} writable={false} permissionCount={6} />);
    expect(screen.getByText("roles.builtin_note")).toBeInTheDocument();
    expect(screen.queryByText("roles.no_permissions")).not.toBeInTheDocument();
  });

  it("keeps the shared read-only note even when the shared role has rows", () => {
    render(<RolePermissionHint builtin={false} writable={false} permissionCount={6} />);
    expect(screen.getByText("roles.shared_readonly_note")).toBeInTheDocument();
    expect(screen.queryByText("roles.no_permissions")).not.toBeInTheDocument();
  });
});
