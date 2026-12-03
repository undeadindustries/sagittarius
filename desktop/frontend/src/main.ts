import "bootstrap";
import { Call, Events } from "@wailsio/runtime";

void Call;
void Events;

const root = document.getElementById("app-root");
if (root) {
  root.textContent = "Sagittarius Desktop loading...";
}
