import { type FormEvent, useState } from "react";
import { request, type Session } from "../api.ts";
import { Logo } from "../icons.tsx";
import { Button, Heading, Problem } from "../ui.tsx";

export function Login({ onLogin }: { onLogin: (s: Session) => void }) {
  const [password, setPassword] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);

  async function submit(e: FormEvent) {
    e.preventDefault();
    setBusy(true);
    setError("");
    try {
      onLogin(await request<Session>("POST", "/session", { password }));
    } catch (e) {
      setError((e as Error).message);
      setBusy(false);
    }
  }

  return (
    <main className="alone">
      <form className="card login" onSubmit={submit}>
        <Logo />
        <Heading soft="Torqbit.">Sign in as admin</Heading>
        <input type="text" name="username" value="admin" autoComplete="username" readOnly hidden />
        <label htmlFor="password">Password</label>
        <input id="password" type="password" autoComplete="current-password" autoFocus required value={password} onChange={(e) => setPassword(e.target.value)} />
        {error && <Problem text={error} />}
        <Button type="submit" kind="primary" disabled={busy}>
          {busy ? "Signing in" : "Sign in"}
        </Button>
        <p className="hint">
          If nobody set a password, Torqbit wrote one to the file <code>admin-password</code> in its data directory.
        </p>
      </form>
    </main>
  );
}
