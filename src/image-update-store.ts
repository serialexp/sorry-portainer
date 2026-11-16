import { createStore } from "solid-js/store";
import { fleet, sessionEnded } from "./fleet-store";
import {
  getStackImages,
  type ServiceImage,
  serviceNames,
  type UpdateStep,
  updateResultTitle,
  updateServices,
} from "./image-updates";
import { StackOperationError } from "./stack-api";

// Image checks and updates for the stack page being shown. The stack page's
// service rows read it directly, like the fleet store.

type ImageUpdateState = {
  host: string;
  stack: string;
  services: ServiceImage[];
  /** True until the first check of this stack answers. */
  loading: boolean;
  /** A forced check (Check now) is running. */
  checking: boolean;
  error: string;
  /** The service whose confirm row is open. */
  confirm: string;
  /** The confirm strip for updating every service that is behind is open. */
  confirmAll: boolean;
  /** The services being updated; empty when none is. */
  updating: string[];
  /** The step the update reported last; empty until the first. */
  step: UpdateStep | "";
  /** The last update's result, shown with the stack's other operation results. */
  result: { failed: boolean; title: string; output: string } | null;
  /** Counts finished updates, so the stack page reloads after each. */
  completed: number;
  /** Unix seconds, ticked while a stack page is open, for "checked X ago". */
  now: number;
};

const [state, setState] = createStore<ImageUpdateState>({
  host: "",
  stack: "",
  services: [],
  loading: false,
  checking: false,
  error: "",
  confirm: "",
  confirmAll: false,
  updating: [],
  step: "",
  result: null,
  completed: 0,
  now: Math.floor(Date.now() / 1000),
});

export const imageUpdates = state;

let request = 0;
/** Counts updates, so a step from one that ended is not shown for the next. */
let updateRun = 0;

const current = (host: string, stack: string) => state.host === host && state.stack === stack;

/** Starts over for another stack page: nothing checked, nothing open. */
export function showImagesOf(host: string, stack: string) {
  ++request;
  setState({
    host,
    stack,
    services: [],
    loading: false,
    checking: false,
    error: "",
    confirm: "",
    confirmAll: false,
    updating: [],
    step: "",
    result: null,
  });
}

/**
 * Checks the shown stack's images. A page open uses the agent's cached
 * answers; Check now (force) asks the registry again. While busy is set the
 * rows say "Checking…" instead of showing answers that are known to be stale.
 */
export async function checkImages(force = false, busy = force) {
  const { host, stack } = state;
  if (!host || !stack || fleet.demo) return;
  const id = ++request;
  setState({ error: "", loading: !state.services.length, checking: busy });
  try {
    const images = await getStackImages(host, stack, force);
    if (id !== request || !current(host, stack)) return;
    setState({ services: images.services ?? [] });
  } catch (cause) {
    if (id === request && current(host, stack) && !sessionEnded(cause))
      setState({ error: cause instanceof Error ? cause.message : "Could not check images." });
  } finally {
    if (id === request) setState({ loading: false, checking: false });
  }
  tick();
}

export function serviceImage(service: string): ServiceImage | undefined {
  return state.services.find((img) => img.service === service);
}

export function askUpdate(service: string) {
  setState({ confirm: service, confirmAll: false });
}

export function askUpdateAll() {
  setState({ confirm: "", confirmAll: true });
}

export function cancelUpdate() {
  setState({ confirm: "", confirmAll: false });
}

/** Whether service is part of the update that is running. */
export function isUpdating(service: string): boolean {
  return state.updating.includes(service);
}

export function hideUpdateResult() {
  setState({ result: null });
}

export function tick() {
  setState({ now: Math.floor(Date.now() / 1000) });
}

/**
 * Pulls the services' images and, when the stack runs, recreates them
 * together (one service, or every one that is behind); then checks again.
 */
export async function confirmUpdate(services: string[], stackRuns: boolean) {
  const { host, stack } = state;
  const run = [...services];
  const id = ++updateRun;
  setState({ confirm: "", confirmAll: false, updating: run, step: "", result: null });
  try {
    const done = await updateServices(host, stack, run, (step) => {
      if (current(host, stack) && id === updateRun) setState({ step });
    });
    if (!current(host, stack)) return;
    setState({ result: { failed: false, title: updateResultTitle(run, stackRuns), output: done.output ?? "" } });
  } catch (cause) {
    if (current(host, stack) && !sessionEnded(cause))
      setState({
        result: {
          failed: true,
          title: cause instanceof Error ? cause.message : `Could not update ${serviceNames(run)}.`,
          output: cause instanceof StackOperationError ? cause.output : "",
        },
      });
  } finally {
    if (current(host, stack)) {
      setState((s) => ({ updating: [], step: "", completed: s.completed + 1 }));
      // The agent forgot its cached answers for the images, so this asks the
      // registry for those images only; until it answers, the old answers are stale.
      void checkImages(false, true);
    }
  }
}
