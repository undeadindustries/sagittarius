// Vertex AI and Gemini Enterprise setup guide modals and pure text builders.

import { btn, clearNode, el } from "./dom.ts";
import { rpc } from "./rpc.ts";

/** How long the Copy button shows its result label before resetting. */
const COPY_FEEDBACK_MS = 1200;

export interface VertexHowToStep {
  title: string;
  note?: string;
  command?: string;
}

export interface VertexHowToContent {
  project: string;
  licensingNote: string;
  adcSteps: VertexHowToStep[];
  serviceAccountSteps: VertexHowToStep[];
}

export interface EnterpriseHowToContent {
  project: string;
  engine: string;
  licensingNote: string;
  steps: VertexHowToStep[];
}

/**
 * Produces the structured Vertex AI setup steps for both user ADC login and
 * Service Account key authentication, substituting projectHint when supplied.
 */
export function buildVertexHowToContent(projectHint = ""): VertexHowToContent {
  const project = projectHint.trim() || "YOUR_PROJECT_ID";
  const saEmail = `sagittarius-vertex@${project}.iam.gserviceaccount.com`;
  return {
    project,
    licensingNote:
      "Vertex AI (aiplatform.googleapis.com) bills pay-as-you-go per token to a Google Cloud project. If you have a per-user Gemini Enterprise Standard or Plus seat license, select the Gemini Enterprise provider instead, because raw Vertex AI calls do not consume per-seat Gemini Enterprise licenses and service accounts cannot hold them. To authenticate to Vertex AI as your Google user without creating a key, use Option A (gcloud ADC). To use a key file or keychain secret, use Option B (Service Account).",
    adcSteps: [
      {
        title: "1. Enable the Vertex AI API on your project",
        command: `gcloud services enable aiplatform.googleapis.com --project ${project}`,
      },
      {
        title: "2. Grant Vertex AI User (roles/aiplatform.user) to your Google user",
        note: "Skip if you already have roles/aiplatform.user or Owner/Editor on this project.",
        command: `gcloud projects add-iam-policy-binding ${project} \\\n  --member="user:YOU@YOUR_DOMAIN" \\\n  --role="roles/aiplatform.user"`,
      },
      {
        title: "3. Sign in with Application Default Credentials",
        command: `gcloud auth application-default login\ngcloud auth application-default set-quota-project ${project}`,
      },
      {
        title: "4. Connect in Sagittarius",
        note: `Leave Service Account JSON blank (or click Clear SA Key), set project to ${project} (location defaults to global), and click Test Vertex Connection.`,
      },
    ],
    serviceAccountSteps: [
      {
        title: "1. Enable the Vertex AI API and create the Service Account",
        note: "Or in Google Cloud Console: IAM & Admin > Service Accounts > Create Service Account.",
        command: `gcloud services enable aiplatform.googleapis.com --project ${project}\ngcloud iam service-accounts create sagittarius-vertex \\\n  --display-name="Sagittarius Vertex AI" \\\n  --project ${project}`,
      },
      {
        title: "2. Grant the Vertex AI User role (roles/aiplatform.user)",
        command: `gcloud projects add-iam-policy-binding ${project} \\\n  --member="serviceAccount:${saEmail}" \\\n  --role="roles/aiplatform.user"`,
      },
      {
        title: "3. Mint a JSON key (if allowed by organization policy)",
        note: "Requires org policy iam.disableServiceAccountKeyCreation not to block key creation. Otherwise use Option A (gcloud ADC).",
        command: `gcloud iam service-accounts keys create ~/sagittarius-vertex-key.json \\\n  --iam-account="${saEmail}"\nchmod 600 ~/sagittarius-vertex-key.json`,
      },
      {
        title: "4. Store the key in Sagittarius and test",
        note: `Paste the JSON into Service Account Key JSON and click Save SA Key (stored in OS keychain, never settings.json). Delete ~/sagittarius-vertex-key.json afterward (or set credentialsFile to the 0600 path), set project to ${project}, and click Test Vertex Connection.`,
      },
    ],
  };
}

/**
 * Produces the 4-step Gemini Enterprise (Discovery Engine streamAssist) setup
 * guide for human Google Workspace / Cloud Identity OAuth/ADC login.
 */
export function buildEnterpriseHowToContent(
  projectId = "",
  engineId = "",
): EnterpriseHowToContent {
  const project = projectId.trim() || "YOUR_PROJECT_ID";
  const engine = engineId.trim() || "YOUR_ENGINE_ID";
  return {
    project,
    engine,
    licensingNote:
      "Gemini Enterprise calls Discovery Engine (:streamAssist) on discoveryengine.googleapis.com with your human Google identity so requests use your per-user Gemini Enterprise Standard or Plus seat license. Never use a service account key, because service accounts cannot hold a per-user Gemini Enterprise license.",
    steps: [
      {
        title: "1. Sign in with your licensed Google Workspace or Cloud Identity account",
        note: "Use your human Google account. Never use a service account key, as service accounts cannot hold a per-user Gemini Enterprise license.",
        command: "gcloud auth application-default login",
      },
      {
        title: "2. Set your Google Cloud quota project",
        note: "Required so Application Default Credentials send the X-Goog-User-Project header.",
        command: `gcloud auth application-default set-quota-project ${project}`,
      },
      {
        title: "3. Enable Discovery Engine API and verify IAM roles",
        note: `Ensure your account has roles/discoveryengine.agentspaceUser (Gemini Enterprise User) and roles/serviceusage.serviceUsageConsumer on ${project}, and that discoveryengine.googleapis.com is enabled.`,
        command: `gcloud services enable discoveryengine.googleapis.com --project=${project}`,
      },
      {
        title: "4. Enter your App / Engine ID in Sagittarius and test",
        note: `Find your App / Engine ID in Google Cloud Console -> Gemini Enterprise (Agentspace) -> Apps. Enter project (${project}), location (global, us, or eu), and engine (${engine}) in Sagittarius, then click Test Connection.`,
      },
    ],
  };
}

function renderStepCard(step: VertexHowToStep): HTMLElement {
  const children: HTMLElement[] = [
    el("div", { className: "fw-semibold small mb-1", text: step.title }),
  ];
  if (step.note) {
    children.push(el("div", { className: "small text-secondary mb-2", text: step.note }));
  }
  if (step.command) {
    const cmdText = step.command;
    // Copy goes through the native CopyText binding: WKWebView/WebKitGTK may
    // reject navigator.clipboard without a secure context or user grant.
    const showCopyResult = (label: string): void => {
      copyBtn.textContent = label;
      window.setTimeout(() => {
        copyBtn.textContent = "Copy";
      }, COPY_FEEDBACK_MS);
    };
    const copyBtn = btn("Copy", "btn btn-sm btn-outline-info py-0 px-2", () => {
      rpc
        .copyText(cmdText)
        .then(() => showCopyResult("Copied"))
        .catch((err: unknown) => {
          console.warn("setup guide: copy failed", err);
          showCopyResult("Copy failed");
        });
    });
    children.push(
      el("div", { className: "d-flex align-items-start gap-2 bg-black border border-secondary rounded p-2" }, [
        el("pre", { className: "mb-0 small font-monospace flex-grow-1 text-light overflow-auto", text: cmdText }),
        copyBtn,
      ]),
    );
  }
  return el("div", { className: "border border-secondary rounded p-2 mb-2 bg-dark" }, children);
}

function openSetupGuideDialog(
  titleId: string,
  titleText: string,
  scrollChildren: readonly HTMLElement[],
): void {
  const closeBtn = btn("Close (Esc)", "btn btn-sm btn-outline-secondary", () => dialog.close());
  const dialog = el(
    "dialog",
    {
      className: "sag-dialog shadow-lg",
      attrs: { "aria-labelledby": titleId },
    },
    [
      el("div", { className: "d-flex align-items-center justify-content-between border-bottom border-secondary px-3 py-2" }, [
        el("h2", { id: titleId, className: "h6 mb-0 fw-semibold", text: titleText }),
        closeBtn,
      ]),
      el("div", { className: "p-3 overflow-auto sag-scroll-75vh" }, scrollChildren),
    ],
  );

  dialog.addEventListener("close", () => dialog.remove());
  dialog.addEventListener("click", (ev) => {
    if (ev.target === dialog) dialog.close();
  });
  document.body.appendChild(dialog);
  dialog.showModal();
  closeBtn.focus();
}

/**
 * Opens a stacked <dialog> showing step-by-step Google Cloud Vertex AI
 * pay-as-you-go setup instructions for both gcloud ADC and Service Account keys.
 */
export function openVertexHowToModal(projectHint = ""): void {
  const content = buildVertexHowToContent(projectHint);
  let activeTab: "adc" | "sa" = "adc";

  const bodyEl = el("div");
  const adcTabBtn = btn("Option A: Your Google Account (gcloud ADC)", "btn btn-sm btn-primary", () => {
    activeTab = "adc";
    renderBody();
  });
  const saTabBtn = btn("Option B: Service Account Key", "btn btn-sm btn-outline-secondary", () => {
    activeTab = "sa";
    renderBody();
  });

  const renderBody = (): void => {
    adcTabBtn.className = activeTab === "adc" ? "btn btn-sm btn-primary" : "btn btn-sm btn-outline-secondary";
    saTabBtn.className = activeTab === "sa" ? "btn btn-sm btn-primary" : "btn btn-sm btn-outline-secondary";
    clearNode(bodyEl);
    const steps = activeTab === "adc" ? content.adcSteps : content.serviceAccountSteps;
    for (const step of steps) {
      bodyEl.appendChild(renderStepCard(step));
    }
  };
  renderBody();

  openSetupGuideDialog("sag-vertex-howto-title", "Google Cloud Vertex AI Setup Guide", [
    el("div", { className: "alert alert-info py-2 small mb-3", text: content.licensingNote }),
    el("div", { className: "btn-group btn-group-sm mb-3", attrs: { role: "group", "aria-label": "Authentication method" } }, [
      adcTabBtn,
      saTabBtn,
    ]),
    bodyEl,
  ]);
}

/**
 * Opens a stacked <dialog> showing step-by-step Google Gemini Enterprise
 * setup instructions for licensed human OAuth / ADC login.
 */
export function openEnterpriseHowToModal(projectId = "", engineId = ""): void {
  const content = buildEnterpriseHowToContent(projectId, engineId);
  const stepsEl = el("div");
  for (const step of content.steps) {
    stepsEl.appendChild(renderStepCard(step));
  }

  openSetupGuideDialog("sag-enterprise-howto-title", "Google Gemini Enterprise Setup Guide", [
    el("div", { className: "alert alert-info py-2 small mb-3", text: content.licensingNote }),
    stepsEl,
  ]);
}
