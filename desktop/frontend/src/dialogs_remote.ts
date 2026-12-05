import { btn, clearNode, el, formatError } from "./dom.ts";
import { formatHostStateBadge } from "./format.ts";
import { rpc } from "./rpc.ts";
import type { RemoteHostItem, RemoteTestResult } from "./types.ts";
import type { WorkspaceController } from "./workspace.ts";

export async function renderRemoteHostsBody(
  bodyEl: HTMLElement,
  ws: WorkspaceController,
  openBrowseForHost: (hostId: string) => void,
): Promise<void> {
  let editing: RemoteHostItem | null = null;
  let probeMessage = "";
  let probeError = false;

  const load = async (flash = "", isErr = false): Promise<void> => {
    clearNode(bodyEl);
    let hosts: RemoteHostItem[] = [];
    let aliases: string[] = [];
    try {
      const res = await rpc.remoteList();
      hosts = res.hosts ?? [];
      aliases = res.sshAliases ?? [];
      ws.setRemoteHosts(hosts, aliases);
    } catch (e) {
      bodyEl.appendChild(
        el("div", { className: "alert alert-danger small mb-0", text: formatError(e) }),
      );
      return;
    }

    if (flash) {
      bodyEl.appendChild(
        el("div", {
          className: isErr ? "alert alert-danger py-2 small" : "alert alert-info py-2 small",
          text: flash,
        }),
      );
    }
    if (probeMessage) {
      bodyEl.appendChild(
        el("div", {
          className: probeError
            ? "alert alert-warning py-2 small font-monospace"
            : "alert alert-secondary py-2 small font-monospace",
          text: probeMessage,
        }),
      );
    }

    bodyEl.appendChild(
      el("p", {
        className: "small text-secondary mb-2",
        text: "Run tools on a remote Linux or macOS machine over system OpenSSH while keeping your LLM API keys and turn loop on this Mac.",
      }),
    );

    if (hosts.length > 0) {
      const list = el("div", { className: "list-group mb-3" });
      for (const h of hosts) {
        const badge = formatHostStateBadge(h.id, h.state, h.brainRemoteEnabled);
        const titleRow = el("div", { className: "d-flex align-items-center gap-2 flex-wrap" }, [
          el("span", {
            className: badge ? badge.dotClass : "sag-status-dot",
            attrs: { "aria-hidden": "true" },
          }),
          el("span", { className: "fw-semibold", text: h.label || h.id }),
          el("code", { className: "small text-info", text: h.ssh }),
          ...(h.port ? [el("span", { className: "small text-secondary", text: `:${h.port}` })] : []),
          ...(badge
            ? [
                el("span", {
                  className: `small font-monospace ${badge.toneClass}`,
                  text: `(${badge.stateWord})`,
                }),
              ]
            : []),
          ...(h.brainRemoteEnabled
            ? [
                el("span", {
                  className: h.brainRemoteConsented
                    ? "badge text-bg-warning"
                    : "badge text-bg-danger",
                  text: h.brainRemoteConsented ? "Brain-Remote" : "Consent Required",
                }),
              ]
            : []),
        ]);

        const subParts: string[] = [`id: ${h.id}`];
        if (h.defaultRoot) subParts.push(`default: ${h.defaultRoot}`);
        if (h.remoteOS && h.remoteArch) subParts.push(`${h.remoteOS}/${h.remoteArch}`);
        if (h.remoteVersion) subParts.push(h.remoteVersion);

        const actions = el("div", { className: "d-flex flex-wrap gap-1 flex-shrink-0" }, [
          btn("Open Folder…", "btn btn-sm btn-outline-info py-0", () => {
            openBrowseForHost(h.id);
          }),
          btn("Test", "btn btn-sm btn-outline-light py-0", () => {
            void runTestAndMaybeProvision(bodyEl, h, (msg, err) => {
              probeMessage = msg;
              probeError = err;
              void load();
            });
          }),
          btn("Edit", "btn btn-sm btn-outline-secondary py-0", () => {
            editing = h;
            void load();
          }),
          btn("Remove", "btn btn-sm btn-outline-danger py-0", () => {
            void rpc
              .remoteRemove(h.id)
              .then(async () => {
                await ws.refreshLists();
                await load(`Removed remote host "${h.id}".`);
              })
              .catch((e) => load(formatError(e), true));
          }),
        ]);

        list.appendChild(
          el(
            "div",
            {
              className:
                "list-group-item bg-dark text-light border-secondary d-flex justify-content-between align-items-center gap-2 flex-wrap",
            },
            [
              el("div", { className: "min-w-0" }, [
                titleRow,
                el("div", {
                  className: "small text-secondary font-monospace text-truncate",
                  text: subParts.join(" · "),
                }),
                ...(h.lastError
                  ? [el("div", { className: "small text-danger mt-1", text: h.lastError })]
                  : []),
              ]),
              actions,
            ],
          ),
        );
      }
      bodyEl.appendChild(list);
    }

    // Add / Edit form
    const formTitle = editing ? `Edit Remote Host "${editing.id}"` : "Add Remote SSH Host";
    const idInp = el("input", {
      id: "rem-host-id",
      className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
      attrs: {
        type: "text",
        value: editing?.id ?? "",
        placeholder: "dev-server (optional; derived from SSH host if blank)",
        ...(editing ? { readonly: "readonly" } : {}),
      },
    });
    const sshInp = el("input", {
      id: "rem-host-ssh",
      className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
      attrs: {
        type: "text",
        value: editing?.ssh ?? "",
        placeholder: "user@hostname or ~/.ssh/config alias",
        list: "rem-ssh-aliases-list",
      },
    });
    const aliasDatalist = el("datalist", { id: "rem-ssh-aliases-list" });
    for (const a of aliases) {
      aliasDatalist.appendChild(el("option", { attrs: { value: a } }));
    }

    const labelInp = el("input", {
      id: "rem-host-label",
      className: "form-control form-control-sm bg-black text-light border-secondary",
      attrs: {
        type: "text",
        value: editing?.label ?? "",
        placeholder: "Dev Server (optional display label)",
      },
    });
    const portInp = el("input", {
      id: "rem-host-port",
      className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
      attrs: {
        type: "number",
        value: editing?.port ? String(editing.port) : "",
        placeholder: "22",
      },
    });
    const proxyPathInp = el("input", {
      id: "rem-host-proxy",
      className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
      attrs: {
        type: "text",
        value: editing?.proxyPath ?? "",
        placeholder: "optional: remote binary path, or local:/path/to/binary to upload",
      },
    });
    const defaultRootInp = el("input", {
      id: "rem-host-root",
      className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
      attrs: {
        type: "text",
        value: editing?.defaultRoot ?? "",
        placeholder: "/home/user/projects (optional default path)",
      },
    });
    const provSel = el(
      "select",
      {
        id: "rem-host-prov",
        className: "form-select form-select-sm bg-black text-light border-secondary",
      },
      [
        el("option", {
          text: "Ask before installing/updating remote binary (default)",
          attrs: {
            value: "ask",
            ...((editing?.provisioning ?? "ask") !== "never" ? { selected: "selected" } : {}),
          },
        }),
        el("option", {
          text: "Never install remote binary automatically",
          attrs: {
            value: "never",
            ...(editing?.provisioning === "never" ? { selected: "selected" } : {}),
          },
        }),
      ],
    );

    const brainRemoteCb = el("input", {
      id: "rem-brain-enable",
      className: "form-check-input me-2",
      attrs: { type: "checkbox" },
    });
    brainRemoteCb.checked = Boolean(editing?.brainRemoteEnabled);

    const consentCb = el("input", {
      id: "rem-brain-consent",
      className: "form-check-input me-2",
      attrs: { type: "checkbox" },
    });
    consentCb.checked = Boolean(editing?.brainRemoteConsented);

    const consentCard = el(
      "div",
      { className: "alert alert-warning py-2 px-3 small mt-2 mb-2" },
      [
        el("div", {
          className: "fw-semibold mb-1",
          text: "Brain-Remote Security Boundary",
        }),
        el("p", {
          className: "mb-2",
          text: "In brain-remote mode, the agent daemon runs directly on the remote host using that machine's own API keys and continues running after your Mac disconnects. Your local credentials are never sent.",
        }),
        el("div", { className: "form-check" }, [
          consentCb,
          el("label", {
            className: "form-check-label",
            text: "I understand and consent to running the remote daemon on this host.",
            attrs: { for: "rem-brain-consent" },
          }),
        ]),
      ],
    );
    consentCard.hidden = !brainRemoteCb.checked;
    brainRemoteCb.addEventListener("change", () => {
      consentCard.hidden = !brainRemoteCb.checked;
    });

    const aliasChips = el("div", { className: "d-flex flex-wrap gap-1 mb-2" });
    if (aliases.length > 0 && !editing) {
      aliasChips.appendChild(
        el("span", { className: "small text-secondary me-1 align-self-center", text: "~/.ssh/config:" }),
      );
      for (const alias of aliases.slice(0, 10)) {
        aliasChips.appendChild(
          btn(alias, "btn btn-sm btn-outline-secondary py-0 font-monospace", () => {
            sshInp.value = alias;
            if (!idInp.value.trim()) {
              idInp.value = alias;
            }
          }),
        );
      }
    }

    const saveBtn = btn(editing ? "Update Host" : "Add Host", "btn btn-sm btn-primary", () => {
      const ssh = sshInp.value.trim();
      if (!ssh) {
        void load("SSH destination or host alias is required.", true);
        return;
      }
      if (brainRemoteCb.checked && !consentCb.checked) {
        void load("Explicit consent is required to enable brain-remote mode.", true);
        return;
      }
      const parsedPort = Number.parseInt(portInp.value.trim(), 10);
      const port = Number.isFinite(parsedPort) && parsedPort > 0 ? parsedPort : undefined;
      void rpc
        .remoteSave({
          id: idInp.value.trim(),
          ssh,
          ...(port !== undefined ? { port } : {}),
          label: labelInp.value.trim(),
          defaultRoot: defaultRootInp.value.trim(),
          proxyPath: proxyPathInp.value.trim(),
          provisioning: provSel.value,
          brainRemoteEnabled: brainRemoteCb.checked,
          grantBrainConsent: brainRemoteCb.checked && consentCb.checked,
        })
        .then(async (saved) => {
          editing = null;
          await ws.refreshLists();
          await load(`Saved remote host "${saved.id}".`);
        })
        .catch((e) => load(formatError(e), true));
    });

    const formSection = el("fieldset", { className: "border border-secondary rounded p-3" }, [
      el("legend", { className: "float-none w-auto px-2 h6 small mb-2 text-info", text: formTitle }),
      aliasChips,
      aliasDatalist,
      el("div", { className: "row g-2 mb-2" }, [
        el("div", { className: "col-12 col-md-5" }, [
          el("label", { className: "form-label small mb-1", text: "SSH Host / Alias", attrs: { for: "rem-host-ssh" } }),
          sshInp,
        ]),
        el("div", { className: "col-8 col-md-4" }, [
          el("label", { className: "form-label small mb-1", text: "Profile ID", attrs: { for: "rem-host-id" } }),
          idInp,
        ]),
        el("div", { className: "col-4 col-md-3" }, [
          el("label", { className: "form-label small mb-1", text: "Port", attrs: { for: "rem-host-port" } }),
          portInp,
        ]),
      ]),
      el("div", { className: "row g-2 mb-2" }, [
        el("div", { className: "col-12 col-md-5" }, [
          el("label", { className: "form-label small mb-1", text: "Display Label", attrs: { for: "rem-host-label" } }),
          labelInp,
        ]),
        el("div", { className: "col-12 col-md-7" }, [
          el("label", { className: "form-label small mb-1", text: "Default Remote Path", attrs: { for: "rem-host-root" } }),
          defaultRootInp,
        ]),
      ]),
      el("div", { className: "mb-2" }, [
        el("label", { className: "form-label small mb-1", text: "Sagittarius Binary Path", attrs: { for: "rem-host-proxy" } }),
        proxyPathInp,
      ]),
      el("div", { className: "mb-2" }, [
        el("label", { className: "form-label small mb-1", text: "Binary Provisioning", attrs: { for: "rem-host-prov" } }),
        provSel,
      ]),
      el("div", { className: "form-check mt-2" }, [
        brainRemoteCb,
        el("label", {
          className: "form-check-label small",
          text: "Enable brain-remote mode (attach to remote daemon with remote API keys)",
          attrs: { for: "rem-brain-enable" },
        }),
      ]),
      consentCard,
      el("div", { className: "d-flex gap-2 mt-3" }, [
        saveBtn,
        ...(editing
          ? [
              btn("Cancel Edit", "btn btn-sm btn-outline-secondary", () => {
                editing = null;
                void load();
              }),
            ]
          : []),
      ]),
    ]);

    bodyEl.appendChild(formSection);
  };

  await load();
}

async function runTestAndMaybeProvision(
  containerEl: HTMLElement,
  host: RemoteHostItem,
  onDone: (msg: string, isErr: boolean) => void,
): Promise<void> {
  try {
    const res = await rpc.remoteTest(host.id);
    if (!res.ok) {
      onDone(`SSH check failed for ${host.ssh}: ${res.error || "unreachable"}`, true);
      return;
    }
    if (res.needsProvision && host.provisioning !== "never") {
      renderProvisionConfirmBanner(containerEl, host, res, onDone);
      return;
    }
    const binInfo = res.remoteBinaryPath
      ? `${res.remoteBinaryPath} (${res.remoteVersion || "unknown"})`
      : "missing";
    onDone(`Connected to ${host.ssh} (${res.os}/${res.arch}) · binary: ${binInfo}`, false);
  } catch (e) {
    onDone(formatError(e), true);
  }
}

export function renderProvisionConfirmBanner(
  containerEl: HTMLElement,
  host: RemoteHostItem,
  probe: RemoteTestResult,
  onSettled: (msg: string, isErr: boolean) => void,
  onInstalled?: () => void,
): void {
  const targetBin = `${probe.home || "~"}/.sagittarius/bin/sagittarius`;
  const reason = probe.remoteBinaryPath
    ? `Installed version (${probe.remoteVersion || "unknown"}) differs from client (${probe.clientVersion || "current"}).`
    : "Sagittarius is not yet installed on this remote host.";

  const card = el("div", { className: "alert alert-warning small mb-3" }, [
    el("div", { className: "fw-semibold mb-1", text: `Install Sagittarius on ${host.label || host.id}?` }),
    el("div", { className: "mb-1", text: reason }),
    el("div", {
      className: "font-monospace small mb-2",
      text: `Host: ${host.ssh} (${probe.os ?? "?"}/${probe.arch ?? "?"}) · Target: ${targetBin} · Source: ${probe.provisionSource ?? "github-release"} (SHA-256 verified)`,
    }),
    el("div", { className: "d-flex gap-2" }, [
      btn("Install Verified Binary", "btn btn-sm btn-warning", () => {
        card.textContent = "Installing and verifying SHA-256 checksum on remote host…";
        void rpc
          .remoteProvision(host.id, true)
          .then((res) => {
            onSettled(
              `Installed ${res.version || "sagittarius"} at ${res.installedPath || targetBin} (${res.method || "verified"}).`,
              false,
            );
            if (onInstalled) {
              onInstalled();
            }
          })
          .catch((e) => onSettled(`Provisioning failed: ${formatError(e)}`, true));
      }),
      btn("Skip", "btn btn-sm btn-outline-secondary", () => {
        card.remove();
        if (probe.remoteBinaryPath && onInstalled) {
          onInstalled();
        }
      }),
    ]),
  ]);
  containerEl.prepend(card);
}

export async function renderRemoteBrowseBody(
  bodyEl: HTMLElement,
  ws: WorkspaceController,
  initialHostId: string,
  onOpened: () => void,
): Promise<void> {
  clearNode(bodyEl);
  let hosts: RemoteHostItem[] = [];
  try {
    const res = await rpc.remoteList();
    hosts = res.hosts ?? [];
    ws.setRemoteHosts(hosts, res.sshAliases ?? []);
  } catch (e) {
    bodyEl.appendChild(
      el("div", { className: "alert alert-danger small mb-0", text: formatError(e) }),
    );
    return;
  }

  if (hosts.length === 0) {
    bodyEl.append(
      el("div", {
        className: "alert alert-info small",
        text: "Add an SSH remote host profile first before browsing remote directories.",
      }),
      btn("Configure Remote Hosts…", "btn btn-sm btn-primary", () => {
        ws.openRemoteHostsDialog();
      }),
    );
    return;
  }

  const initialHost = hosts.find((h) => h.id === initialHostId) ?? hosts[0];
  let activeHostId = initialHost ? initialHost.id : "";
  let currentPath = initialHost?.defaultRoot ?? "";

  const bannerSlot = el("div");
  const hostSel = el(
    "select",
    {
      id: "rem-browse-host",
      className: "form-select form-select-sm bg-black text-light border-secondary",
    },
    hosts.map((h) =>
      el("option", {
        text: `${h.label || h.id} (${h.ssh})`,
        attrs: {
          value: h.id,
          ...(h.id === activeHostId ? { selected: "selected" } : {}),
        },
      }),
    ),
  );

  const pathInp = el("input", {
    id: "rem-browse-path",
    className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
    attrs: {
      type: "text",
      value: currentPath,
      placeholder: "/remote/path (leave blank for $HOME)",
    },
  });

  const entriesList = el("div", { className: "list-group mt-2 mb-3" });
  let browseSeq = 0;

  const loadDir = async (targetPath: string): Promise<void> => {
    const seq = ++browseSeq;
    const reqHostId = activeHostId;
    clearNode(entriesList);
    entriesList.appendChild(
      el("div", { className: "text-secondary small py-2", text: "Listing remote directory…" }),
    );
    try {
      const res = await rpc.remoteBrowse(reqHostId, targetPath);
      if (seq !== browseSeq || reqHostId !== activeHostId) {
        return;
      }
      currentPath = res.path;
      pathInp.value = res.path;
      clearNode(entriesList);

      if (res.path !== "/") {
        const idx = res.path.lastIndexOf("/");
        const parentPath = idx <= 0 ? "/" : res.path.slice(0, idx);
        const upBtn = el(
          "button",
          {
            className:
              "list-group-item list-group-item-action bg-dark text-info border-secondary small font-monospace",
            attrs: { type: "button" },
            text: `.. (up to ${parentPath})`,
          },
        );
        upBtn.addEventListener("click", () => {
          void loadDir(parentPath);
        });
        entriesList.appendChild(upBtn);
      }

      const dirs = (res.entries ?? []).filter((e) => e.isDir);
      if (dirs.length === 0) {
        entriesList.appendChild(
          el("div", {
            className: "list-group-item bg-dark text-secondary border-secondary small",
            text: "(no subdirectories)",
          }),
        );
      }
      for (const entry of dirs) {
        const row = el(
          "button",
          {
            className:
              "list-group-item list-group-item-action bg-dark text-light border-secondary d-flex justify-content-between align-items-center py-1",
            attrs: { type: "button" },
          },
          [
            el("span", { className: "font-monospace small text-truncate", text: `▸ ${entry.name}/` }),
            el("span", { className: "small text-secondary", text: "Folder" }),
          ],
        );
        row.addEventListener("click", () => {
          void loadDir(entry.path);
        });
        entriesList.appendChild(row);
      }
    } catch (e) {
      if (seq !== browseSeq || reqHostId !== activeHostId) {
        return;
      }
      clearNode(entriesList);
      entriesList.appendChild(
        el("div", { className: "alert alert-danger small py-2 mb-0", text: formatError(e) }),
      );
    }
  };

  hostSel.addEventListener("change", () => {
    activeHostId = hostSel.value;
    const picked = hosts.find((h) => h.id === activeHostId);
    currentPath = picked?.defaultRoot ?? "";
    void loadDir(currentPath);
  });

  pathInp.addEventListener("keydown", (ev) => {
    if (ev.key === "Enter") {
      ev.preventDefault();
      void loadDir(pathInp.value.trim());
    }
  });

  const openSelected = async (): Promise<void> => {
    const target = pathInp.value.trim() || currentPath;
    if (!target) {
      return;
    }
    clearNode(bannerSlot);
    const hostObj = hosts.find((h) => h.id === activeHostId);
    if (hostObj && hostObj.provisioning !== "never") {
      try {
        const probe = await rpc.remoteTest(activeHostId);
        if (probe.ok && probe.needsProvision) {
          renderProvisionConfirmBanner(
            bannerSlot,
            hostObj,
            probe,
            (msg, isErr) => {
              if (isErr) {
                clearNode(bannerSlot);
                bannerSlot.appendChild(
                  el("div", { className: "alert alert-danger small py-2", text: msg }),
                );
              }
            },
            () => {
              onOpened();
              void ws.openAndSelectProject(target, activeHostId);
            },
          );
          return;
        }
      } catch {
        // Proceed to openAndSelectProject so the underlying error surfaces cleanly.
      }
    }
    onOpened();
    await ws.openAndSelectProject(target, activeHostId);
  };

  bodyEl.append(
    bannerSlot,
    el("div", { className: "mb-2" }, [
      el("label", { className: "form-label small mb-1", text: "Remote SSH Host", attrs: { for: "rem-browse-host" } }),
      hostSel,
    ]),
    el("label", { className: "form-label small mb-1", text: "Remote Workspace Path", attrs: { for: "rem-browse-path" } }),
    el("div", { className: "d-flex gap-1 mb-2" }, [
      pathInp,
      btn("Go", "btn btn-sm btn-outline-light", () => {
        void loadDir(pathInp.value.trim());
      }),
    ]),
    entriesList,
    el("div", { className: "d-flex justify-content-between gap-2" }, [
      btn("Manage Hosts…", "btn btn-sm btn-outline-secondary", () => {
        ws.openRemoteHostsDialog();
      }),
      btn("Open Remote Workspace", "btn btn-sm btn-primary", () => {
        void openSelected();
      }),
    ]),
  );

  await loadDir(currentPath);
}
