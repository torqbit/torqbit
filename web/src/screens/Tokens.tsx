import { type FormEvent, useState } from "react";
import { request, type TokenCreated, type TokenList, useApi } from "../api.ts";
import { ago, count, date } from "../format.ts";
import { Button } from "../components/ui/button.tsx";
import { Input } from "../components/ui/input.tsx";
import { copyText, Heading, Problem, Rows, Sub, Terminal } from "../ui.tsx";

export function Tokens() {
  const { data, error, reload } = useApi<TokenList>("/tokens");
  const [name, setName] = useState("");
  const [created, setCreated] = useState<TokenCreated>();
  const [copied, setCopied] = useState(false);
  const [failed, setFailed] = useState("");

  async function run(action: () => Promise<void>) {
    setFailed("");
    try {
      await action();
      reload();
    } catch (e) {
      setFailed((e as Error).message);
    }
  }

  function create(e: FormEvent) {
    e.preventDefault();
    run(async () => {
      setCreated(await request<TokenCreated>("POST", "/tokens", { name }));
      setCopied(false);
      setName("");
    });
  }

  function remove(id: number, name: string) {
    if (!confirm(`Delete the token "${name}"? Scripts that use it stop working at once.`)) return;
    run(async () => {
      await request("DELETE", `/tokens/${id}`);
      if (created?.token.id === id) setCreated(undefined);
    });
  }

  if (!data) return error ? <Problem text={error} retry={reload} /> : null;
  return (
    <>
      <Heading title="API tokens">Scripts use a token instead of the password. It can do everything you can, except manage tokens.</Heading>
      <form className="flex flex-wrap items-end gap-3 border-y py-5" onSubmit={create}>
        <div className="grid w-full max-w-72 gap-2">
          <label htmlFor="name" className="font-medium">Name</label>
          <Input id="name" required maxLength={100} placeholder="Weekly report" value={name} onChange={(e) => setName(e.target.value)} />
        </div>
        <Button type="submit" variant="default">
          Create token
        </Button>
      </form>
      {failed && <Problem text={failed} />}
      {created && (
        <div className="grid gap-3 rounded-md bg-background p-4 shadow-card" role="status">
          <div>
            <h2 className="font-medium">Copy the token for {created.token.name} now</h2>
            <p className="text-muted-foreground">It is not shown again.</p>
          </div>
          <Terminal text={created.secret} />
          <Button variant="default" className="justify-self-start" onClick={async () => setCopied(await copyText(created.secret))}>
            {copied ? "Copied" : "Copy token"}
          </Button>
        </div>
      )}
      <h2 className="font-medium">{count(data.tokens.length, "token")}</h2>
      {data.tokens.length > 0 && (
        <Rows>
          {data.tokens.map((t) => (
            <li key={t.id} className="flex min-h-13 items-center justify-between gap-4 px-4 py-2">
              <div className="min-w-0">
                <strong className="block font-medium wrap-anywhere">{t.name}</strong>
                <Sub>
                  Created {date(t.created_at)}. {t.last_used_at ? `Last used ${ago(t.last_used_at)}.` : "Never used."}
                </Sub>
              </div>
              <Button size="sm" className="text-danger-foreground" aria-label={`Delete ${t.name}`} onClick={() => remove(t.id, t.name)}>
                Delete
              </Button>
            </li>
          ))}
        </Rows>
      )}
    </>
  );
}
