import "bootstrap";
import { DialogController } from "./dialogs.ts";
import { WorkspaceController } from "./workspace.ts";

function boot(): void {
  const rootEl = document.getElementById("app-root");
  if (!rootEl) {
    throw new Error("missing #app-root container");
  }

  const dialogs = new DialogController();
  const workspace = new WorkspaceController(rootEl, {
    openDialog: (name) => dialogs.open(name),
  });
  dialogs.bindWorkspace(workspace);

  void workspace.start();
}

if (document.readyState === "loading") {
  document.addEventListener("DOMContentLoaded", boot);
} else {
  boot();
}
