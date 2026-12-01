import { describe, expect, it } from "vitest";
import { dsnForForm, dsnForPayload } from "./database-dsn";

describe("dsnForPayload", () => {
  it("sends the SQLite path verbatim", () => {
    expect(dsnForPayload("sqlite", "file:./ragflow-x.db?cache=shared")).toBe("file:./ragflow-x.db?cache=shared");
    expect(dsnForPayload("sqlite", "/var/lib/ragflow-x/rgx.db")).toBe("/var/lib/ragflow-x/rgx.db");
  });

  it("never sends a DSN under postgres — not even the form's own placeholder", () => {
    // This is the whole point of the module: the postgres branch renders no DSN
    // input, so whatever the form still holds is a leftover (usually the SQLite
    // placeholder). Submitting it would put a value on the wire that no one can
    // see and that only the server's `persistedDSN` rule keeps from mattering.
    expect(dsnForPayload("postgres", "file:./ragflow-x.db?cache=shared")).toBe("");
    expect(dsnForPayload("postgres", "postgres://user:secret@db:5432/ragflow_x")).toBe("");
    expect(dsnForPayload("postgres", undefined)).toBe("");
  });
});

describe("dsnForForm", () => {
  it("seeds SQLite with the default path when the server has none", () => {
    expect(dsnForForm("sqlite", "")).toBe("file:./ragflow-x.db?cache=shared");
    expect(dsnForForm("sqlite", undefined)).toBe("file:./ragflow-x.db?cache=shared");
    expect(dsnForForm("sqlite", "/tmp/x.db")).toBe("/tmp/x.db");
  });

  it("keeps a postgres connection string out of the form even if one arrives", () => {
    // The config view does not carry it (doc/develop/346 §2.7), but a console
    // talking to an older server might get one. A password does not belong in
    // the DOM, so the field stays empty and the operator keeps editing the
    // discrete fields.
    expect(dsnForForm("postgres", "")).toBe("");
    expect(dsnForForm("postgres", "postgres://user:secret@db:5432/ragflow_x")).toBe("");
    expect(dsnForForm("postgres", "file:./ragflow-x.db?cache=shared")).toBe("");
  });
});
