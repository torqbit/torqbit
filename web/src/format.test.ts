import assert from "node:assert/strict";
import { test } from "node:test";
import { ago, byImportance, count, label, measure, saving, short, usd } from "./format.ts";

test("money", () => {
  assert.equal(usd(11836.36), "$11,836");
  assert.equal(usd(7.5), "$7.50");
  assert.equal(usd(0), "$0");
  assert.equal(saving(12), "Saves about $12 a month");
  assert.equal(saving(0), "No direct saving");
});

test("counts", () => {
  assert.equal(count(1, "finding"), "1 finding");
  assert.equal(count(1200, "finding"), "1,200 findings");
});

test("ages", () => {
  const now = Date.parse("2026-01-10T12:00:00Z");
  assert.equal(ago("2026-01-10T11:59:40Z", now), "just now");
  assert.equal(ago("2026-01-10T11:15:00Z", now), "45 min ago");
  assert.equal(ago("2026-01-10T11:00:00Z", now), "1 hour ago");
  assert.equal(ago("2026-01-07T12:00:00Z", now), "3 days ago");
  assert.equal(short("2026-01-10T11:59:40Z", now), "now");
  assert.equal(short("2026-01-10T11:15:00Z", now), "45m");
  assert.equal(short("2026-01-09T12:00:00Z", now), "24h");
  assert.equal(short("2026-01-07T12:00:00Z", now), "3d");
  assert.equal(short("2025-12-01T12:00:00Z", now), "5w");
});

test("measurements", () => {
  assert.equal(measure("cpu_avg_pct", "2.43"), "2.4%");
  assert.equal(measure("monthly_cost_usd", "280.32"), "$280");
  assert.equal(measure("current", "m5.2xlarge"), "m5.2xlarge");
  assert.equal(measure("cpu_avg_pct", undefined), "–");
  assert.equal(measure("avg_prompt_tokens", "3357.142"), "3,357");
  assert.equal(label("something_new"), "something new");
});

test("evidence order", () => {
  const keys = ["zzz", "cpu_avg_pct", "recommended", "aaa", "current"].map((key) => ({ key }));
  assert.deepEqual(keys.sort(byImportance).map((e) => e.key), ["current", "recommended", "cpu_avg_pct", "aaa", "zzz"]);
});
