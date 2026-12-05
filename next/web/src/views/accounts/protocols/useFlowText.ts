// The JSON view of the protocol card (DESIGN-2026-12-05-PROTOCOL-FLOW §4)
// over the protocol editor's state: its text is the flow by exit (flowJSON),
// read back into the state when it changed. A text that does not parse is
// kept for the user to correct, and the view is left only once it parses.
import { ref, watch, type Ref } from 'vue'
import type { ProtocolColumns } from './protocolBinding'
import { flowText, fromFlow, isFlowProblem, parseFlow, toFlow, type FlowProblem } from './flowJSON'
import type { ScopeState } from './protocolScope'

export type ProtocolView = 'visual' | 'json'

/** What the JSON view reads and writes. */
export interface FlowTextSource {
  columns: Readonly<Ref<ProtocolColumns>>
  /** The account's model list, which the flow names models from. */
  models: () => readonly string[]
  state: () => ScopeState
  setState: (s: ScopeState) => void
}

/** The text of the state. */
const shownText = ({ columns, models, state }: FlowTextSource) => flowText(toFlow(columns.value, state(), models()))

/**
 * The state a text stands for, or its problem; null for the text the state
 * is shown as: the state is not rewritten in the flow's terms only for
 * being viewed.
 */
function readText(src: FlowTextSource, text: string): ScopeState | FlowProblem | null {
  if (text === shownText(src)) return null
  const doc = parseFlow(text)
  return isFlowProblem(doc) ? doc : fromFlow(src.columns.value, doc, src.state(), src.models())
}

/** The text and its problem: a text that did not parse is kept for the user to correct, and replaces the state once it does. */
function useText(src: FlowTextSource) {
  const text = ref('')
  const textProblem = ref<FlowProblem | null>(null)
  return {
    text, textProblem,
    /** Reads the text back into the state; false (and a problem) when it cannot. */
    syncText(): boolean {
      const read = readText(src, text.value)
      textProblem.value = read && isFlowProblem(read) ? read : null
      if (read && !isFlowProblem(read)) src.setState(read)
      return !textProblem.value
    },
    /** Writes the state into the text, unless the text did not parse. */
    showState() {
      if (!textProblem.value) text.value = shownText(src)
    }
  }
}

export function useFlowText(src: FlowTextSource) {
  const view = ref<ProtocolView>('visual')
  const { showState, ...json } = useText(src)
  /** Switches the view; the JSON view is left only once its text parses. */
  function setView(next: ProtocolView) {
    if (next === view.value || (view.value === 'json' && !json.syncText())) return
    if (next === 'json') json.text.value = shownText(src)
    view.value = next
  }
  // What the card changes while the JSON view is open is written into its text, in the flow's form.
  watch(src.state, () => {
    if (view.value === 'json') showState()
  }, { flush: 'sync' })
  return {
    view, ...json, setView,
    /** Commits the JSON view before a save; false when its text is invalid. */
    commitPending: () => view.value !== 'json' || json.syncText(),
    /** Back to the visual view, without a problem: an account was loaded. */
    resetView: () => {
      json.textProblem.value = null
      view.value = 'visual'
    }
  }
}
