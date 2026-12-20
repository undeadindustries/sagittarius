import type { DialogController } from "./dialogs.ts";
import { WorkspaceController } from "./workspace.ts";

function boot(): void {
  const rootEl = document.getElementById("app-root");
  if (!rootEl) {
    throw new Error("missing #app-root container");
  }

  let dialogsPromise: Promise<DialogController> | null = null;
  let workspace: WorkspaceController | null = null;

  const loadDialogs = (): Promise<DialogController> => {
    if (!dialogsPromise) {
      dialogsPromise = import("./dialogs.ts")
        .then(({ DialogController: Ctor }) => {
          const ctrl = new Ctor();
          if (workspace) {
            ctrl.bindWorkspace(workspace);
          }
          return ctrl;
        })
        .catch((err: unknown) => {
          dialogsPromise = null;
          throw err;
        });
    }
    return dialogsPromise;
  };

  workspace = new WorkspaceController(rootEl, {
    openDialog: (name) => {
      void loadDialogs()
        .then((ctrl) => ctrl.open(name))
        .catch((err: unknown) => {
          console.error(`failed to load dialog "${name}":`, err);
        });
    },
  });

  void workspace.start();
}

if (document.readyState === "loading") {
  document.addEventListener("DOMContentLoaded", boot);
} else {
  boot();
}
