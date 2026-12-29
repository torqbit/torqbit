import { type FormEvent, useState } from "react";
import { request, type Session } from "../api.ts";
import { Button } from "../components/ui/button.tsx";
import { Input } from "../components/ui/input.tsx";
import { Icon, Logo } from "../icons.tsx";
import { Problem } from "../ui.tsx";

export function Login({ onLogin }: { onLogin: (s: Session) => void }) {
  const [password, setPassword] = useState("");
  const [visible, setVisible] = useState(false);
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
    <main className="grid min-h-screen place-items-center bg-background p-5">
      <form className="w-full max-w-[400px] rounded-md bg-muted shadow-dialog" onSubmit={submit}>
        <div className="grid gap-8 rounded-md bg-background px-6 py-8 shadow-panel sm:px-10">
          <div className="grid justify-items-center gap-6 text-center">
            <Logo className="size-11" />
            <div className="grid gap-1">
              <h1 className="text-lg font-bold">Sign in to Torqbit</h1>
              <p className="text-muted-foreground">Enter the admin password of this server</p>
            </div>
          </div>
          <input type="text" name="username" value="admin" autoComplete="username" readOnly hidden />
          <div className="grid gap-2">
            <label htmlFor="password" className="font-medium">Password</label>
            <div className="relative">
              <Input id="password" type={visible ? "text" : "password"} className="pr-9" placeholder="Enter your password" autoComplete="current-password" autoFocus required value={password} onChange={(e) => setPassword(e.target.value)} />
              <Button variant="ghost" size="icon-sm" className="absolute top-1 right-1" aria-label="Show password" aria-pressed={visible} onClick={() => setVisible(!visible)}>
                <Icon name={visible ? "hide" : "show"} />
              </Button>
            </div>
            {error && <Problem text={error} />}
          </div>
          <Button type="submit" variant="default" disabled={busy}>
            {busy ? "Signing in" : "Continue"}
            {!busy && <Icon name="play" className="opacity-60" />}
          </Button>
        </div>
        <p className="px-6 py-4 text-xs font-medium text-muted-foreground sm:px-10">
          If nobody set a password, Torqbit wrote one to the file <code>admin-password</code> in its data directory.
        </p>
      </form>
    </main>
  );
}
