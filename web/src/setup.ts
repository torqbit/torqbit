/**
 * Turns the answers of a setup form into the settings and commands to copy.
 * Nothing is sent or saved, and secrets appear only as <placeholders>.
 * The Kubernetes steps assume the release name and namespace of the README.
 */
export type Place = "kubernetes" | "server";
export type Values = Record<string, string>;

export interface Field {
  name: string;
  label: string;
  hint?: string;
  placeholder: string;
  optional?: boolean;
  /** Several values, separated by commas, spaces or new lines. */
  many?: boolean;
  pattern: RegExp;
  problem: string;
}

export interface Method {
  id: string;
  place: Place;
  name: string;
  hint: string;
  fields: Field[];
}

export interface Step {
  title: string;
  text?: string;
  /** What the code goes into, when it is not a command. */
  file?: string;
  code?: string;
}

export interface Provider {
  id: "aws" | "gcp" | "azure";
  name: string;
  /** What one server can read: "One server reads one <name> <covers>." */
  covers: string;
  methods: Method[];
  steps: (method: string, values: Values, sources: string[]) => Step[];
}

export const placeNames: Record<Place, string> = { kubernetes: "In Kubernetes, with the Helm chart", server: "On a server or laptop" };

export function list(value = ""): string[] {
  return [...new Set(value.split(/[\s,]+/).filter(Boolean))];
}

/** The problem with each field that has one. */
export function check(method: Method, values: Values): Values {
  const problems: Values = {};
  for (const f of method.fields) {
    const value = (values[f.name] ?? "").trim();
    const parts = f.many ? list(value) : [value].filter(Boolean);
    if (parts.length === 0) {
      if (!f.optional) problems[f.name] = "Fill this in.";
      continue;
    }
    const wrong = parts.find((p) => !f.pattern.test(p));
    if (wrong !== undefined) problems[f.name] = f.many ? `"${wrong}" does not look right. ${f.problem}` : f.problem;
  }
  return problems;
}

const yamlList = (items: string[]) => `[${items.map((i) => JSON.stringify(i)).join(", ")}]`;
const patchSecret = (keys: Values): Step => ({
  title: "Add the credentials to the chart's Secret",
  text: "Replace the placeholders first. Other keys in the Secret stay as they are. If it does not exist yet, create it first with: kubectl -n torqbit create secret generic torqbit-secrets",
  code: `kubectl -n torqbit patch secret torqbit-secrets --type merge -p '${JSON.stringify({ stringData: keys })}'`,
});
const exports = (keys: Values): Step => ({
  title: "Give the credentials to the server",
  text: "Set these where Torqbit is started, for example in its service file. Replace the placeholders. Do not put them in quotas.yaml.",
  code: Object.entries(keys).map(([k, v]) => `export ${k}='${v}'`).join("\n"),
});

/** The last steps, which put the settings in place. */
function apply(place: Place, provider: Provider["id"], settings: string[], values: string[] = []): Step[] {
  const block = [`${provider}:`, ...settings.map((s) => "  " + s)];
  const indent = (lines: string[], by: number) => lines.map((l) => " ".repeat(by) + l);
  if (place === "kubernetes")
    return [
      {
        title: "Add the settings to your Helm values",
        text: "Merge this with what the file already has, including its lists. If config.audit.providers is set there, add this source to it.",
        file: "my-values.yaml",
        code: [...values, "config:", "  audit:", ...indent(block, 4)].join("\n"),
      },
      {
        title: "Upgrade and restart Torqbit",
        text: "It scans when it starts. The Integrations page then shows the result.",
        code: "helm upgrade torqbit deploy/helm/torqbit -n torqbit -f my-values.yaml\nkubectl -n torqbit rollout restart deploy/torqbit",
      },
    ];
  return [
    {
      title: "Change the settings",
      text: `Replace the ${provider} block under audit. ${values.length > 0 ? "Torqbit cannot detect this sign-in method, so the source has to be named. Only the listed providers are scanned, so list every one you use." : "If audit.providers is not empty, add this source to it."}`,
      file: "quotas.yaml",
      code: ["audit:", ...indent([...values, ...block], 2)].join("\n"),
    },
    { title: "Test the connection", text: `The table should show ${provider} with the status ok.`, code: `torqbit audit --config quotas.yaml --providers ${provider}` },
    { title: "Restart Torqbit", text: "It scans when it starts. The Integrations page then shows the result." },
  ];
}

// "ai" was the removed built-in AI gateway; naming it would stop the audit.
const named = (provider: string, sources: string[]) => [`providers: ${yamlList([...new Set([...sources.filter((s) => s !== "ai"), provider])])}`];

// AWS

const region = /^[a-z]{2,4}(-[a-z]+)+-\d$/;
const regions: Field = {
  name: "regions",
  label: "Regions to scan",
  hint: "Separate them with commas. Leave empty to scan every region your account has enabled.",
  placeholder: "us-east-1, eu-west-1",
  optional: true,
  many: true,
  pattern: region,
  problem: "A region looks like us-east-1.",
};

const awsPolicy: Step = {
  title: "Save the read-only policy",
  text: "These are the only calls Torqbit makes.",
  file: "torqbit-policy.json",
  code: JSON.stringify(
    {
      Version: "2012-10-17",
      Statement: [
        {
          Effect: "Allow",
          Action: ["ec2:DescribeInstances", "ec2:DescribeVolumes", "ec2:DescribeRegions", "rds:DescribeDBInstances", "cloudwatch:GetMetricData", "sts:GetCallerIdentity"],
          Resource: "*",
        },
      ],
    },
    null,
    2,
  ),
};
const awsUser: Step = {
  title: "Create a user with an access key",
  text: "The last command prints the key ID and the secret. AWS shows the secret only once.",
  code: `aws iam create-user --user-name torqbit
aws iam put-user-policy --user-name torqbit --policy-name torqbit-readonly --policy-document file://torqbit-policy.json
aws iam create-access-key --user-name torqbit`,
};
const awsKeys = { AWS_ACCESS_KEY_ID: "<access-key-id>", AWS_SECRET_ACCESS_KEY: "<secret-access-key>" };

function partition(r: string): string {
  if (r.startsWith("cn-")) return "aws-cn";
  if (r.startsWith("eusc-")) return "aws-eusc";
  return r.startsWith("us-gov-") ? "aws-us-gov" : "aws";
}

export const aws: Provider = {
  id: "aws",
  name: "AWS",
  covers: "account",
  methods: [
    {
      id: "irsa",
      place: "kubernetes",
      name: "IAM role for the pod",
      hint: "For EKS. There is no key to store or rotate. Uses eksctl.",
      fields: [
        { name: "account", label: "AWS account ID", placeholder: "123456789012", pattern: /^\d{12}$/, problem: "An account ID has 12 digits." },
        { name: "cluster", label: "EKS cluster name", placeholder: "production", pattern: /^[A-Za-z0-9][A-Za-z0-9_-]{0,99}$/, problem: "Use letters, digits, hyphens and underscores." },
        { name: "clusterRegion", label: "Region of the cluster", placeholder: "us-east-1", pattern: region, problem: "A region looks like us-east-1." },
        regions,
      ],
    },
    { id: "secret", place: "kubernetes", name: "Access key", hint: "For any cluster. The key is kept in a Kubernetes Secret.", fields: [regions] },
    {
      id: "profile",
      place: "server",
      name: "AWS profile",
      hint: "Uses a profile from ~/.aws, including single sign-on.",
      fields: [{ name: "profile", label: "Profile name", placeholder: "default", pattern: /^[\w.@/+-]+$/, problem: "Use letters, digits and . _ - / + @, without spaces." }, regions],
    },
    { id: "keys", place: "server", name: "Access key", hint: "For any machine. The key is kept in the server's environment.", fields: [regions] },
    {
      id: "instance",
      place: "server",
      name: "Instance role",
      hint: "For EC2. There is no key to store or rotate.",
      fields: [{ name: "role", label: "Name of the instance's IAM role", placeholder: "torqbit-server", pattern: /^[\w+=,.@][\w+=,.@-]{0,63}$/, problem: "Enter the role's name, not its ARN." }, regions],
    },
  ],
  steps(method, v, sources) {
    const chosen = list(v.regions);
    const scan = `regions: ${yamlList(chosen.length > 0 ? chosen : ["all"])}`;
    // A profile in the settings would win over every other credential.
    const noProfile = [scan, 'profile: ""'];
    switch (method) {
      case "irsa": {
        const arn = `arn:${partition(v.clusterRegion ?? "")}:iam::${v.account}`;
        return [
          awsPolicy,
          {
            title: "Create the role",
            text: "Only Torqbit's service account in this cluster can use it.",
            code: `aws iam create-policy --policy-name torqbit-readonly --policy-document file://torqbit-policy.json
eksctl utils associate-iam-oidc-provider --cluster ${v.cluster} --region ${v.clusterRegion} --approve
eksctl create iamserviceaccount --cluster ${v.cluster} --region ${v.clusterRegion} --namespace torqbit --name torqbit --role-name torqbit-readonly --role-only --attach-policy-arn ${arn}:policy/torqbit-readonly --approve`,
          },
          ...apply("kubernetes", "aws", [scan], ["serviceAccount:", "  annotations:", `    eks.amazonaws.com/role-arn: ${arn}:role/torqbit-readonly`]),
        ];
      }
      case "secret":
        return [awsPolicy, awsUser, patchSecret(awsKeys), ...apply("kubernetes", "aws", [scan])];
      case "keys":
        return [awsPolicy, awsUser, exports(awsKeys), ...apply("server", "aws", noProfile)];
      case "instance":
        return [
          awsPolicy,
          { title: "Give the role read access", code: `aws iam put-role-policy --role-name ${v.role} --policy-name torqbit-readonly --policy-document file://torqbit-policy.json` },
          ...apply("server", "aws", noProfile, named("aws", sources)),
        ];
      default:
        return [
          { ...awsPolicy, title: "Check what the profile can do", text: "It needs these calls. The ReadOnlyAccess policy includes them all." },
          ...apply("server", "aws", [scan, `profile: ${JSON.stringify(v.profile)}`]),
        ];
    }
  },
};

// Google Cloud

const project = /^[a-z][a-z0-9-]{4,28}[a-z0-9]$/;
const projectProblem = "Use the project ID, which looks like acme-prod-1234, not the name or number.";
const projects: Field = {
  name: "projects",
  label: "Project IDs to scan",
  hint: "Separate them with commas. Torqbit gets three viewer roles on each one.",
  placeholder: "acme-prod, acme-staging",
  many: true,
  pattern: project,
  problem: projectProblem,
};
const home: Field = {
  name: "home",
  label: "Project for the service account",
  hint: "The account Torqbit signs in with is created here.",
  placeholder: "acme-prod",
  pattern: project,
  problem: projectProblem,
};

const enableApis = (ids: string[]): Step => ({
  title: "Turn on the APIs Torqbit reads",
  text: "This changes nothing for an API that is already on.",
  code: ids.map((p) => `gcloud services enable compute.googleapis.com sqladmin.googleapis.com monitoring.googleapis.com --project ${p}`).join("\n"),
});

function gcpAccount(v: Values): { email: string; steps: Step[] } {
  const ids = list(v.projects);
  const email = `torqbit-auditor@${v.home}.iam.gserviceaccount.com`;
  const grants = ids.flatMap((p) =>
    ["compute", "cloudsql", "monitoring"].map((r) => `gcloud projects add-iam-policy-binding ${p} --member serviceAccount:${email} --role roles/${r}.viewer --condition None`),
  );
  return {
    email,
    steps: [
      enableApis([...new Set([v.home ?? "", ...ids])]),
      {
        title: "Create a read-only service account",
        text: "If a command says the account does not exist, wait a minute and run it again.",
        code: [`gcloud iam service-accounts create torqbit-auditor --project ${v.home}`, ...grants].join("\n"),
      },
    ],
  };
}

const gcpKey = (email: string): Step => ({
  title: "Create a key",
  text: "It is saved as torqbit-gcp-key.json in the current folder. Some organizations do not allow keys.",
  code: `gcloud iam service-accounts keys create torqbit-gcp-key.json --iam-account ${email}`,
});

export const gcp: Provider = {
  id: "gcp",
  name: "Google Cloud",
  covers: "sign-in, which can cover several projects",
  methods: [
    {
      id: "workload",
      place: "kubernetes",
      name: "Workload Identity",
      hint: "For GKE. There is no key to store or rotate.",
      fields: [{ ...home, label: "Project of the GKE cluster" }, projects],
    },
    { id: "secret", place: "kubernetes", name: "Service account key", hint: "For any cluster. The key is kept in a Kubernetes Secret.", fields: [home, projects] },
    {
      id: "login",
      place: "server",
      name: "gcloud login",
      hint: "Uses the account you sign in with. Good for a laptop.",
      fields: [{ ...projects, hint: "Separate them with commas." }],
    },
    { id: "key", place: "server", name: "Service account key", hint: "For any machine. The key is a file on the server.", fields: [home, projects] },
    {
      id: "attached",
      place: "server",
      name: "Attached service account",
      hint: "For a Compute Engine virtual machine. There is no key to store or rotate.",
      fields: [
        { ...home, label: "Project of the virtual machine" },
        { name: "vm", label: "Virtual machine name", placeholder: "torqbit-server", pattern: /^[a-z]([a-z0-9-]{0,61}[a-z0-9])?$/, problem: "Use lowercase letters, digits and hyphens." },
        { name: "zone", label: "Zone of the virtual machine", placeholder: "us-central1-a", pattern: /^[a-z]+-[a-z]+\d+-[a-z]$/, problem: "A zone looks like us-central1-a." },
        projects,
      ],
    },
  ],
  steps(method, v, sources) {
    const ids = list(v.projects);
    const scan = [`projects: ${yamlList(ids)}`];
    const account = gcpAccount(v);
    switch (method) {
      case "workload":
        return [
          {
            title: "Check that the cluster has Workload Identity",
            text: "Autopilot clusters always do. On a Standard cluster, Workload Identity Federation for GKE must be on for the cluster and for the node pool that runs Torqbit.",
          },
          ...account.steps,
          {
            title: "Let Torqbit's pod use the service account",
            text: "Only the service account torqbit in the namespace torqbit can use it.",
            code: `gcloud services enable iamcredentials.googleapis.com --project ${v.home}
gcloud iam service-accounts add-iam-policy-binding ${account.email} --project ${v.home} --role roles/iam.workloadIdentityUser --member "serviceAccount:${v.home}.svc.id.goog[torqbit/torqbit]"`,
          },
          ...apply("kubernetes", "gcp", scan, ["serviceAccount:", "  annotations:", `    iam.gke.io/gcp-service-account: ${account.email}`]),
        ];
      case "secret":
        return [
          ...account.steps,
          gcpKey(account.email),
          {
            title: "Store the key in a Kubernetes Secret",
            text: "Then delete the file, because anyone who has it can sign in as this account.",
            code: "kubectl -n torqbit create secret generic torqbit-gcp --from-file=key.json=torqbit-gcp-key.json",
          },
          ...apply("kubernetes", "gcp", scan, [
            "env:",
            "  - name: GOOGLE_APPLICATION_CREDENTIALS",
            "    value: /var/run/torqbit-gcp/key.json",
            "extraVolumes:",
            "  - name: gcp-key",
            "    secret: {secretName: torqbit-gcp}",
            "extraVolumeMounts:",
            "  - name: gcp-key",
            "    mountPath: /var/run/torqbit-gcp",
            "    readOnly: true",
          ]),
        ];
      case "key":
        return [
          ...account.steps,
          gcpKey(account.email),
          {
            title: "Give the key to the server",
            text: "Move the file to the server, where only the user that runs Torqbit can read it. Then set this where Torqbit is started, with the real path.",
            code: "export GOOGLE_APPLICATION_CREDENTIALS='<path to torqbit-gcp-key.json>'",
          },
          ...apply("server", "gcp", scan),
        ];
      case "attached":
        return [
          ...account.steps,
          {
            title: "Attach it to the virtual machine",
            text: "Run this from another machine, because it stops the virtual machine and starts it again. It replaces the service account attached now, so check that nothing else on the machine uses that one.",
            code: `gcloud compute instances stop ${v.vm} --zone ${v.zone} --project ${v.home}
gcloud compute instances set-service-account ${v.vm} --zone ${v.zone} --project ${v.home} --service-account ${account.email} --scopes cloud-platform
gcloud compute instances start ${v.vm} --zone ${v.zone} --project ${v.home}`,
          },
          ...apply("server", "gcp", scan, named("gcp", sources)),
        ];
      default:
        return [
          enableApis(ids),
          {
            title: "Sign in",
            text: "Use the user that runs Torqbit. The account needs the roles Compute Viewer, Cloud SQL Viewer and Monitoring Viewer on each project.",
            code: `gcloud auth application-default login\ngcloud auth application-default set-quota-project ${ids[0]}`,
          },
          ...apply("server", "gcp", scan),
        ];
    }
  },
};

// Azure

const subscriptions: Field = {
  name: "subscriptions",
  label: "Subscription IDs",
  hint: "Separate them with commas. Torqbit gets the Reader role on each one.",
  placeholder: "00000000-0000-0000-0000-000000000000",
  many: true,
  pattern: /^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$/i,
  problem: "A subscription ID looks like 00000000-0000-0000-0000-000000000000.",
};
const group: Field = { name: "group", label: "Resource group", placeholder: "production", pattern: /^\w([\w.-]{0,88}[\w-])?$/, problem: "Use letters, digits, hyphens, underscores and periods." };
const azureKeys = { AZURE_TENANT_ID: "<tenant>", AZURE_CLIENT_ID: "<appId>", AZURE_CLIENT_SECRET: "<password>" };

function principal(ids: string[]): Step {
  return {
    title: "Create a read-only identity",
    text: "It prints appId, password and tenant. Azure shows the password only once.",
    code: `az ad sp create-for-rbac --name torqbit-auditor --role Reader --scopes ${ids.map((s) => "/subscriptions/" + s).join(" ")}`,
  };
}

const assignReader = (ids: string[]) =>
  ids.map((s) => `az role assignment create --assignee-object-id "$PRINCIPAL" --assignee-principal-type ServicePrincipal --role Reader --scope /subscriptions/${s}`).join("\n");

export const azure: Provider = {
  id: "azure",
  name: "Azure",
  covers: "sign-in, which can cover several subscriptions",
  methods: [
    {
      id: "workload",
      place: "kubernetes",
      name: "Workload identity",
      hint: "For AKS. There is no secret to store or rotate.",
      fields: [
        { ...group, label: "Resource group of the cluster" },
        { name: "cluster", label: "AKS cluster name", placeholder: "production", pattern: /^[A-Za-z0-9]([\w-]{0,61}[A-Za-z0-9])?$/, problem: "Use letters, digits, hyphens and underscores." },
        subscriptions,
      ],
    },
    { id: "secret", place: "kubernetes", name: "Service principal", hint: "For any cluster. Its secret is kept in a Kubernetes Secret.", fields: [subscriptions] },
    {
      id: "cli",
      place: "server",
      name: "Azure CLI login",
      hint: "Uses the account you sign in with. Good for a laptop.",
      fields: [{ ...subscriptions, optional: true, hint: "Separate them with commas. Leave empty to scan every enabled subscription your account can read." }],
    },
    { id: "principal", place: "server", name: "Service principal", hint: "For any machine. Its secret is kept in the server's environment.", fields: [subscriptions] },
    {
      id: "managed",
      place: "server",
      name: "Managed identity",
      hint: "For an Azure virtual machine. There is no secret to store or rotate.",
      fields: [
        { ...group, label: "Resource group of the virtual machine" },
        { name: "vm", label: "Virtual machine name", placeholder: "torqbit-server", pattern: /^[A-Za-z0-9]([\w.-]{0,62}\w)?$/, problem: "Use letters, digits, hyphens, underscores and periods." },
        subscriptions,
      ],
    },
  ],
  steps(method, v, sources) {
    const ids = list(v.subscriptions);
    const scan = [`subscriptions: ${yamlList(ids)}`];
    switch (method) {
      case "workload":
        return [
          {
            title: "Create a read-only identity",
            text: "The first command turns on workload identity for the cluster and can take a few minutes. The last one prints the client ID for the next step.",
            code: `az aks update -g ${v.group} -n ${v.cluster} --enable-oidc-issuer --enable-workload-identity
az identity create -g ${v.group} -n torqbit-auditor
PRINCIPAL=$(az identity show -g ${v.group} -n torqbit-auditor --query principalId -o tsv)
${assignReader(ids)}
az identity federated-credential create -g ${v.group} --identity-name torqbit-auditor --name torqbit --issuer "$(az aks show -g ${v.group} -n ${v.cluster} --query oidcIssuerProfile.issuerUrl -o tsv)" --subject system:serviceaccount:torqbit:torqbit --audience api://AzureADTokenExchange
az identity show -g ${v.group} -n torqbit-auditor --query clientId -o tsv`,
          },
          ...apply("kubernetes", "azure", scan, [
            "serviceAccount:",
            "  annotations:",
            '    azure.workload.identity/client-id: "<client-id>"',
            "podLabels:",
            '  azure.workload.identity/use: "true"',
          ]),
        ];
      case "secret":
        return [principal(ids), patchSecret(azureKeys), ...apply("kubernetes", "azure", scan)];
      case "principal":
        return [principal(ids), exports(azureKeys), ...apply("server", "azure", scan)];
      case "managed":
        return [
          {
            title: "Give the virtual machine a read-only identity",
            code: `PRINCIPAL=$(az vm identity assign -g ${v.group} -n ${v.vm} --query systemAssignedIdentity -o tsv)\n${assignReader(ids)}`,
          },
          ...apply("server", "azure", scan, named("azure", sources)),
        ];
      default:
        return [
          { title: "Sign in", text: "Use the user that runs Torqbit. The account needs the Reader role on each subscription.", code: "az login" },
          ...apply("server", "azure", scan),
        ];
    }
  },
};

export const providers: Provider[] = [aws, gcp, azure];
