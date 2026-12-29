import { type FormEvent, useEffect, useRef, useState } from "react";
import { type SourceList, useApi } from "../api.ts";
import { Button } from "../components/ui/button.tsx";
import { Input } from "../components/ui/input.tsx";
import { check, type Field, type Place, placeNames, type Provider, type Step, type Values } from "../setup.ts";
import { copyText, Heading, Terminal, TextLink } from "../ui.tsx";

const places = Object.keys(placeNames) as Place[];

export function IntegrationSetup({ provider, demo }: { provider: Provider; demo: boolean }) {
  const { data } = useApi<SourceList>("/sources");
  const [place, setPlace] = useState<Place>("kubernetes");
  const [chosen, setChosen] = useState("");
  const [values, setValues] = useState<Values>({});
  const [problems, setProblems] = useState<Values>({});
  const [steps, setSteps] = useState<Step[]>();
  const result = useRef<HTMLHeadingElement>(null);

  const methods = provider.methods.filter((m) => m.place === place);
  const method = methods.find((m) => m.id === chosen) ?? methods[0]!;

  useEffect(() => {
    if (!steps) return;
    result.current?.focus({ preventScroll: true });
    result.current?.scrollIntoView({ block: "start" });
  }, [steps]);

  // Steps on screen always belong to the answers above them.
  function change(update: () => void) {
    update();
    setSteps(undefined);
    setProblems({});
  }

  function submit(e: FormEvent) {
    e.preventDefault();
    const found = check(method, values);
    setProblems(found);
    const first = method.fields.find((f) => found[f.name]);
    if (first) {
      setSteps(undefined);
      document.getElementById(first.name)?.focus();
      return;
    }
    const trimmed = Object.fromEntries(Object.entries(values).map(([k, v]) => [k, v.trim()]));
    // The demo reports every source, and none of them is really set up.
    const used = demo ? [] : (data?.sources ?? []).filter((s) => s.status !== "skipped").map((s) => s.id);
    setSteps(provider.steps(method.id, trimmed, used));
  }

  return (
    <>
      <div className="grid gap-3">
        <TextLink to="/integrations" className="justify-self-start">
          Integrations
        </TextLink>
        <Heading title={`Set up ${provider.name}`}>
          Answer these to get the settings and commands to copy. Torqbit saves nothing from this form and never asks for a secret here. One server reads one {provider.name}{" "}
          {provider.covers}.
        </Heading>
      </div>
      <form className="grid max-w-2xl gap-6 border-y py-5" onSubmit={submit} noValidate>
        <Choices label="Where does Torqbit run?" name="place" value={place} options={places.map((p) => ({ id: p, name: placeNames[p] }))} onChange={(v) => change(() => setPlace(v as Place))} />
        <Choices label="How should it sign in?" name="method" value={method.id} options={methods} onChange={(v) => change(() => setChosen(v))} />
        {method.fields.map((f) => (
          <TextField key={f.name} field={f} value={values[f.name] ?? ""} problem={problems[f.name]} onChange={(v) => change(() => setValues({ ...values, [f.name]: v }))} />
        ))}
        <Button type="submit" variant="default" className="justify-self-start">
          Show the steps
        </Button>
      </form>
      {steps && (
        <section className="grid max-w-3xl gap-5" aria-labelledby="steps">
          <div>
            <h2 id="steps" ref={result} tabIndex={-1} className="scroll-mt-5 font-medium outline-none">
              Steps to connect {provider.name}
            </h2>
            {place === "kubernetes" && (
              <p className="text-muted-foreground">
                These assume the release and the namespace are both called <code>torqbit</code>. Run Helm from the Torqbit repository.
              </p>
            )}
          </div>
          <ol className="grid gap-6">
            {steps.map((s, i) => (
              <StepItem key={s.title} step={s} number={i + 1} />
            ))}
          </ol>
        </section>
      )}
    </>
  );
}

function Choices({ label, name, value, options, onChange }: { label: string; name: string; value: string; options: { id: string; name: string; hint?: string }[]; onChange: (id: string) => void }) {
  return (
    <fieldset className="grid gap-2">
      <legend className="mb-2 font-medium">{label}</legend>
      {options.map((o) => (
        <label key={o.id} className="flex cursor-pointer items-start gap-3 rounded-md bg-background px-3 py-2 shadow-outline hover:bg-muted has-checked:ring-1 has-checked:ring-primary">
          <input type="radio" name={name} value={o.id} checked={value === o.id} onChange={() => onChange(o.id)} className="mt-0.5 size-4 shrink-0 accent-primary" />
          <span>
            <span className="font-medium">{o.name}</span>
            {o.hint && <span className="block text-muted-foreground">{o.hint}</span>}
          </span>
        </label>
      ))}
    </fieldset>
  );
}

function TextField({ field, value, problem, onChange }: { field: Field; value: string; problem?: string; onChange: (value: string) => void }) {
  const described = [field.hint && `${field.name}-hint`, problem && `${field.name}-problem`].filter(Boolean).join(" ");
  return (
    <div className="grid gap-2">
      <label htmlFor={field.name} className="font-medium">
        {field.label}
        {field.optional && <span className="font-normal text-muted-foreground"> (optional)</span>}
      </label>
      <Input
        id={field.name}
        value={value}
        placeholder={field.placeholder}
        autoComplete="off"
        autoCapitalize="none"
        spellCheck={false}
        required={!field.optional}
        aria-invalid={problem ? true : undefined}
        aria-describedby={described || undefined}
        className="aria-invalid:ring-1 aria-invalid:ring-danger"
        onChange={(e) => onChange(e.target.value)}
      />
      {field.hint && (
        <p id={`${field.name}-hint`} className="text-muted-foreground">
          {field.hint}
        </p>
      )}
      {problem && (
        <p id={`${field.name}-problem`} className="text-danger-foreground">
          {problem}
        </p>
      )}
    </div>
  );
}

function StepItem({ step, number }: { step: Step; number: number }) {
  const [copied, setCopied] = useState(false);
  const { code } = step;
  return (
    <li className="grid gap-2">
      <div className="flex items-end justify-between gap-4">
        <div>
          <h3 className="font-medium">
            {number}. {step.title}
          </h3>
          {step.text && <p className="text-pretty wrap-anywhere text-muted-foreground">{step.text}</p>}
          {step.file && (
            <p className="text-muted-foreground">
              File: <code>{step.file}</code>
            </p>
          )}
        </div>
        {code && (
          <Button size="sm" aria-label={`${copied ? "Copied" : "Copy"}: ${step.title}`} onClick={async () => setCopied(await copyText(code))}>
            {copied ? "Copied" : "Copy"}
          </Button>
        )}
      </div>
      {code && <Terminal text={code} />}
    </li>
  );
}
