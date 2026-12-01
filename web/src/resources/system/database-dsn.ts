// The system-settings page renders a DSN input only for SQLite, but it used to
// submit `dsn` for *every* driver — including the `file:./ragflow-x.db?cache=shared`
// placeholder it seeds the form with. That value is harmless in the payload (the
// postgres driver ignores SQLite-shaped strings, see `doc/develop/346`) but it is
// not honest: the client sent a field it never showed, and the only thing keeping
// an operator's `RGX_DB_DSN` from being overwritten was a server-side rule.
//
// So the rule lives here, in one pure function, and the component asks it. The
// backend still refuses to persist a SQLite-shaped value under postgres
// (`persistedDSN`) — two guards for the same promise, because the console may run
// against an older server, and a stale console must not be able to do by accident
// what the newer one refuses.
export type DatabaseDriver = "postgres" | "sqlite";

/** The value worth submitting for this driver. */
export function dsnForPayload(driver: DatabaseDriver, dsn: string | undefined | null): string {
  // Only SQLite has a DSN the operator can edit here. For postgres the connection
  // string is a deployment knob (`RGX_DB_DSN`): it decides *where* to connect,
  // which is not something this form can change.
  return driver === "sqlite" ? (dsn ?? "") : "";
}

/** The value the form should hold after loading the config view. */
export function dsnForForm(driver: DatabaseDriver, dsn: string | undefined | null): string {
  if (driver === "sqlite") return dsn || "file:./ragflow-x.db?cache=shared";
  // A postgres config view never carries its connection string (it holds a
  // password), so the field starts empty. If the server does send one, keep it
  // out of the form rather than printing a credential into the DOM.
  return "";
}
