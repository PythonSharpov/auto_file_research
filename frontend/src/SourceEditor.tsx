import { useState, useEffect, useRef } from "react";
import { EditorState } from "@codemirror/state";
import { EditorView } from "@codemirror/view";
import { basicSetup } from "codemirror";
import { python } from "@codemirror/lang-python";
import { separator } from "./libraryModel";

export function SourceEditor({
  text,
  set,
  py,
  readOnly,
}: {
  text: string;
  set: (v: string) => void;
  py: boolean;
  readOnly: boolean;
}) {
  const host = useRef<HTMLDivElement>(null);
  const [initialText] = useState(text);
  useEffect(() => {
    const view = new EditorView({
      parent: host.current!,
      doc: initialText,
      extensions: [
        basicSetup,
        EditorView.cspNonce.of(
          document.querySelector<HTMLMetaElement>('meta[name="afr-style"]')
            ?.content ?? "",
        ),
        ...(py ? [python()] : []),
        EditorState.lineSeparator.of(separator(initialText)),
        EditorState.readOnly.of(readOnly),
        EditorView.editable.of(!readOnly),
        EditorView.contentAttributes.of({ "aria-label": "Исходный текст" }),
        EditorView.updateListener.of((u) => {
          if (u.docChanged) set(u.state.sliceDoc());
        }),
      ],
    });
    return () => view.destroy();
  }, [initialText, set, py, readOnly]);
  return <div className="source-editor" ref={host} />;
}
