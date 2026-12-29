import { type FormEvent, useState } from "react";
import { request, type TokenCreated, type TokenList, useApi } from "../api.ts";
import { ago, count, date } from "../format.ts";
import { Button, copyText, Heading, Problem } from "../ui.tsx";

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
      <Heading soft="API tokens.">{count(data.tokens.length, "token")}</Heading>
      <p className="lead">Scripts use a token instead of the password. It can do everything you can, except manage tokens.</p>
      <form className="inline" onSubmit={create}>
        <label htmlFor="name">Name</label>
        <input id="name" required maxLength={100} placeholder="Weekly report" value={name} onChange={(e) => setName(e.target.value)} />
        <Button type="submit" kind="primary">
          Create token
        </Button>
      </form>
      {failed && <Problem text={failed} />}
      {created && (
        <div className="card note" role="status">
          <h2>Copy the token for {created.token.name} now</h2>
          <p>It is not shown again.</p>
          <pre className="terminal" tabIndex={0}>
            <code>{created.secret}</code>
          </pre>
          <Button kind="primary" onClick={async () => setCopied(await copyText(created.secret))}>
            {copied ? "Copied" : "Copy token"}
          </Button>
        </div>
      )}
      {data.tokens.length > 0 && (
        <ul className="card rows">
          {data.tokens.map((t) => (
            <li key={t.id} className="token">
              <div className="what">
                <strong>{t.name}</strong>
                <span className="sub">
                  Created {date(t.created_at)}. {t.last_used_at ? `Last used ${ago(t.last_used_at)}.` : "Never used."}
                </span>
              </div>
              <Button onClick={() => remove(t.id, t.name)}>Delete</Button>
            </li>
          ))}
        </ul>
      )}
    </>
  );
}
