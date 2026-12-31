import assert from "node:assert/strict";
import { test } from "node:test";
import { aws, azure, check, gcp, list, providers, type Values } from "./setup.ts";

const id = "11111111-2222-3333-4444-555555555555";
const id2 = "66666666-2222-3333-4444-555555555555";
const good: Values = { account: "123456789012", cluster: "prod", clusterRegion: "eu-west-1", regions: "", profile: "audit", role: "server", subscriptions: `${id}, ${id2}`, group: "rg-prod", vm: "vm1", home: "acme-ops", projects: "acme-prod, acme-dev", zone: "us-central1-a" };
const all = (p = aws, m = "", v: Values = {}, sources: string[] = []) => p.steps(m, { ...good, ...v }, sources).map((s) => s.code ?? "").join("\n");

test("every method gives steps without a gap", () => {
  for (const p of providers)
    for (const m of p.methods) {
      assert.deepEqual(check(m, good), {}, `${p.id} ${m.id}`);
      const code = all(p, m.id);
      assert.doesNotMatch(code, /undefined|null/, `${p.id} ${m.id}`);
      assert.match(code, new RegExp(`${p.id}:\n`), `${p.id} ${m.id}`);
    }
});

test("lists", () => {
  assert.deepEqual(list(" us-east-1,eu-west-1\n us-east-1 "), ["us-east-1", "eu-west-1"]);
  assert.match(all(aws, "secret"), /regions: \["all"\]/);
  assert.match(all(aws, "secret", { regions: "us-east-1 eu-west-1" }), /regions: \["us-east-1", "eu-west-1"\]/);
  assert.match(all(azure, "cli", { subscriptions: "" }), /subscriptions: \[\]/);
  assert.equal(all(azure, "managed").match(/role assignment create/g)?.length, 2);
});

test("input that could change a command is refused", () => {
  for (const p of providers)
    for (const m of p.methods)
      for (const f of m.fields)
        for (const bad of ["a;reboot", "$(id)", "`id`", "a'b", 'a"b', "a&b", "a|b", "a>b", "a\\b", "--help;"])
          assert.ok(check(m, { ...good, [f.name]: bad })[f.name], `${p.id} ${m.id} ${f.name} ${bad}`);
});

test("required and wrong values", () => {
  const irsa = aws.methods[0]!;
  assert.deepEqual(Object.keys(check(irsa, {})), ["account", "cluster", "clusterRegion"]);
  assert.match(check(irsa, { ...good, regions: "us-east-1, virginia" }).regions!, /"virginia"/);
  for (const r of ["us-gov-west-1", "ap-southeast-7", "il-central-1", "eusc-de-east-1"]) assert.deepEqual(check(irsa, { ...good, regions: r }), {}, r);
});

test("other credentials are not hidden by a profile", () => {
  for (const m of ["keys", "instance"]) assert.match(all(aws, m), /profile: ""/);
});

test("naming a source keeps the ones in use", () => {
  assert.match(all(aws, "instance", {}, ["do", "ai", "aws"]), /providers: \["do", "aws"\]/);
  assert.match(all(azure, "managed", {}, ["litellm"]), /providers: \["litellm", "azure"\]/);
});

test("Google Cloud projects", () => {
  const workload = all(gcp, "workload");
  assert.equal(workload.match(/projects add-iam-policy-binding/g)?.length, 6);
  assert.match(workload, /serviceAccount:acme-ops\.svc\.id\.goog\[torqbit\/torqbit\]/);
  assert.match(workload, /projects: \["acme-prod", "acme-dev"\]/);
  assert.equal(workload.match(/services enable compute/g)?.length, 3);
  assert.equal(all(gcp, "workload", { home: "acme-prod" }).match(/services enable compute/g)?.length, 2);
  assert.match(all(gcp, "attached", {}, ["vllm", "ai"]), /providers: \["vllm", "gcp"\]/);
  assert.match(check(gcp.methods[0]!, { ...good, projects: "acme-prod, 123456789" }).projects!, /"123456789"/);
});

test("the role belongs to the right partition", () => {
  assert.match(all(aws, "irsa"), /arn:aws:iam::123456789012:role/);
  assert.match(all(aws, "irsa", { clusterRegion: "us-gov-west-1" }), /arn:aws-us-gov:iam/);
});
