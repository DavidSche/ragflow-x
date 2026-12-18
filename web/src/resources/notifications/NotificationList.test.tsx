import { describe, expect, it, vi } from "vitest";
import { render, screen } from "@testing-library/react";
import type { ReactNode } from "react";
import { NotificationList, notificationReadPath } from "./NotificationList";

vi.mock("ra-core", async (importOriginal) => ({
  ...(await importOriginal<typeof import("ra-core")>()),
  ListBase: ({ children }: { children?: ReactNode }) => <div>{children}</div>,
  useTranslate: () => (key: string) => key,
  useResourceContext: () => "notifications",
  useGetResourceLabel: () => () => "Notifications",
  useHasDashboard: () => false,
  useNotify: () => vi.fn(),
  useRefresh: () => vi.fn(),
  useRecordContext: () => null,
  List: ({ children }: { children?: ReactNode }) => <div>{children}</div>,
  ListLoadingBar: () => <div data-testid="loading" />,
  DataTable: Object.assign(
    ({ children }: { children?: ReactNode }) => <div>{children}</div>,
    { Col: () => null },
  ),
  SelectInput: () => null,
}));

vi.mock("@tanstack/react-query", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@tanstack/react-query")>()),
  useQueryClient: () => ({ invalidateQueries: vi.fn() }),
  useQuery: () => ({ data: 0 }),
}));

vi.mock("@/components/ui/badge", () => ({
  Badge: ({ children }: { children?: ReactNode }) => <span>{children}</span>,
}));
vi.mock("@/components/ui/button", () => ({
  Button: ({ children }: { children?: ReactNode }) => <button>{children}</button>,
}));
vi.mock("@/components/ui/switch", () => ({
  Switch: () => <input type="checkbox" />,
}));
vi.mock("@/components/admin", () => ({
  List: ({ children }: { children?: ReactNode }) => <div>{children}</div>,
  ListLoadingBar: () => <div data-testid="loading" />,
  DataTable: Object.assign(
    ({ children }: { children?: ReactNode }) => <div>{children}</div>,
    { Col: () => null },
  ),
  SelectInput: () => null,
}));
vi.mock("lucide-react", async (importOriginal) => ({
  ...(await importOriginal<typeof import("lucide-react")>()),
  Bell: () => <span />,
  Check: () => <span />,
}));

describe("NotificationList", () => {
  it("renders the notification inbox", () => {
    render(<NotificationList />);
    expect(screen.getByTestId("loading")).toBeInTheDocument();
  });
});

describe("notificationReadPath", () => {
  it("uses the route the backend actually serves", () => {
    expect(notificationReadPath("n-1")).toBe("/notifications/n-1/read");
  });
});
