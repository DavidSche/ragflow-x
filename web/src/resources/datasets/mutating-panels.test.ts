/**
 * doc/382: the dataset page has five panels that write, and the invalidation table only has rows for
 * the writes somebody remembered. This test is the guard against the *next* panel: it reads the
 * source of every panel on the page and refuses a file that performs a mutating call without either
 * announcing what it moved or writing down why it moves nothing another panel prints.
 *
 * "On the page" includes `resources/logical-documents`: the version timeline and its rollback form
 * (doc/411 M1 / N-02) are mounted under the dataset's document view, and a rollback moves
 * `publication` — the fact the publish queue and the document status card read. A scan that stopped
 * at this directory would have let that write ship unannounced.
 *
 * Three rules, each of which a real defect would otherwise pass:
 *
 *  a. every mutating panel announces, or is listed in `SILENT` with a reason. A file cannot join the
 *     silent set by being forgotten — adding it there is a sentence someone has to write.
 *  b. every name passed to `announceDatasetMutation` is in `DATASET_MUTATIONS`. A typo would be
 *     silently useless at runtime (`factsForMutation` returns `[]`), and TypeScript only catches it
 *     for literals in the same build — an announcement in a file edited later is exactly where a
 *     renamed mutation survives.
 *  c. every mutation in `DATASET_MUTATIONS` is announced by at least one file, and every fact has at
 *     least one reader. A closed table whose rows nobody fires is the `doc/375` failure mode in
 *     reverse: the table looks like coverage, and nothing is covered.
 */
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { describe, expect, it } from "vitest";
import { DATASET_FACTS, DATASET_MUTATIONS } from "../../lib/dataset-refresh";

const HERE = path.dirname(fileURLToPath(import.meta.url));

/** A call that can change server state. `api.get` is not one of them. */
const MUTATING = /\bapi\.(post|put|patch|delete)\s*[<(]/;
const ANNOUNCE = /announceDatasetMutation\(\s*["']([A-Za-z0-9_]+)["']\s*\)/g;
const SUBSCRIBE = /useDatasetFacts\(\s*\[([^\]]*)\]/g;

/**
 * Panels on this page that write and whose writes change nothing another panel prints. Each reason
 * is a claim about a row, not a permission: if the claim stops being true the panel has to start
 * announcing instead of growing this list.
 */
const SILENT: Record<string, string> = {
  "ConfigurationPanel.tsx":
    "dataset config: no panel on this page prints the config, and a config edit moves no source/revision row",
  "DatasetChangeEventsPanel.tsx":
    "ignoring an event changes this panel's own event list; a source row moves only when the worker applies the event",
  "DatasetList.tsx":
    "dataset CRUD from the list page: there is no dataset-show page mounted, so no fact has a reader",
  "KnowledgeCompilationPanel.tsx":
    "compilation runs: the knowledge model has no reader on this page (§8.4 #12 is `skipped` for the same reason)",
  "PublishAttemptReleaseForm.tsx":
    "the release itself announces `publish_settled` (doc/379) — the form is the button, the parent is the announcer",
  "RollbackVersionForm.tsx":
    "the rollback itself announces `version_rollback` (doc/411) — the form is the button, the timeline is the announcer",
  "PublishQueuePanel.tsx":
    "the queue is the actor: a publish decision re-reads itself, and it is the only `publication` reader that acts",
  "RetrievalTestPanel.tsx":
    "the POST is a query (retrieval test), not a mutation: it returns an answer and writes nothing",
};

/** Every directory whose panels are mounted on the dataset page. Filenames are unique across them. */
const PANEL_DIRS = [HERE, path.join(HERE, "..", "logical-documents")];

function panelSources(): { name: string; source: string }[] {
  return PANEL_DIRS.flatMap((dir) =>
    fs
      .readdirSync(dir)
      .filter((name) => name.endsWith(".tsx") && !name.endsWith(".test.tsx"))
      .map((name) => ({ name, source: fs.readFileSync(path.join(dir, name), "utf8") })),
  );
}

function announcedMutations(source: string): string[] {
  return [...source.matchAll(ANNOUNCE)].map((match) => match[1]);
}

function subscribedFacts(source: string): string[] {
  return [...source.matchAll(SUBSCRIBE)].flatMap((match) =>
    match[1]
      .split(",")
      .map((part) => part.trim().replace(/^["']|["']$/g, ""))
      .filter(Boolean),
  );
}

describe("every mutating panel on the dataset page says what it moved", () => {
  it("makes a mutating panel announce, or write down why nothing moved", () => {
    const silent: string[] = [];
    for (const { name, source } of panelSources()) {
      if (!MUTATING.test(source)) continue;
      if (announcedMutations(source).length > 0) continue;
      if (SILENT[name]) continue;
      silent.push(name);
    }
    expect(silent).toEqual([]);
  });

  it("keeps the silent list honest: every entry exists, and only names files that do write", () => {
    const sources = new Map(panelSources().map(({ name, source }) => [name, source]));
    for (const [name, reason] of Object.entries(SILENT)) {
      const source = sources.get(name);
      expect(source, `${name} is listed as silent but does not exist`).toBeDefined();
      expect(MUTATING.test(source ?? ""), `${name} is listed as silent but performs no mutation`).toBe(
        true,
      );
      expect(reason.length).toBeGreaterThan(20);
    }
  });

  it("only announces mutations that are in the closed set", () => {
    const unknown: string[] = [];
    for (const { name, source } of panelSources()) {
      for (const mutation of announcedMutations(source)) {
        if (!(DATASET_MUTATIONS as readonly string[]).includes(mutation)) {
          unknown.push(`${name}: ${mutation}`);
        }
      }
    }
    expect(unknown).toEqual([]);
  });

  it("fires every mutation in the table from at least one panel", () => {
    const announced = new Set(panelSources().flatMap(({ source }) => announcedMutations(source)));
    expect([...DATASET_MUTATIONS].filter((mutation) => !announced.has(mutation))).toEqual([]);
  });

  it("has a reader for every fact", () => {
    const read = new Set(panelSources().flatMap(({ source }) => subscribedFacts(source)));
    expect([...DATASET_FACTS].filter((fact) => !read.has(fact))).toEqual([]);
    // And nothing subscribes to a fact that is not in the closed set.
    expect([...read].filter((fact) => !(DATASET_FACTS as readonly string[]).includes(fact))).toEqual([]);
  });
});
