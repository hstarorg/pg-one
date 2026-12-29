import { PostgreSQL, sql, type SQLNamespace } from "@codemirror/lang-sql";
import { Compartment, EditorState, Prec, Transaction } from "@codemirror/state";
import { EditorView, keymap } from "@codemirror/view";
import { basicSetup } from "codemirror";
import { useEffect, useLayoutEffect, useRef, type RefObject } from "react";
import { useTranslation } from "react-i18next";

const editorTheme = EditorView.theme({
  "&": { fontSize: "0.75rem" },
  ".cm-scroller": { fontFamily: "var(--font-mono), monospace", overflow: "auto", maxHeight: "32rem" },
  ".cm-content": { minHeight: "11rem", padding: "0.5rem 0" },
  ".cm-gutters": { backgroundColor: "var(--muted)", borderRightColor: "var(--border)" },
  "&.cm-focused": { outline: "1px solid var(--ring)" },
});

export function SqlEditor({ value, schema, editorRef, onChange, onRun }: {
  value: string;
  schema: SQLNamespace;
  editorRef: RefObject<EditorView | null>;
  onChange: (value: string) => void;
  onRun: () => void;
}) {
  const { t } = useTranslation();
  const mount = useRef<HTMLDivElement>(null);
  const language = useRef(new Compartment());
  const contentAttrs = useRef(new Compartment());
  const latest = useRef({ value, onChange, onRun });
  useLayoutEffect(() => {
    latest.current = { value, onChange, onRun };
  }, [value, onChange, onRun]);

  useLayoutEffect(() => {
    if (!mount.current) return;
    const view = new EditorView({
      parent: mount.current,
      state: EditorState.create({
        doc: latest.current.value,
        extensions: [
          basicSetup,
          editorTheme,
          language.current.of(sql({ dialect: PostgreSQL })),
          contentAttrs.current.of(
            EditorView.contentAttributes.of({ "aria-label": t("sql.editorAria"), spellcheck: "false" }),
          ),
          Prec.high(keymap.of([{
            key: "Mod-Enter",
            run: () => {
              latest.current.onRun();
              return true;
            },
          }])),
          EditorView.updateListener.of((update) => {
            if (update.docChanged) {
              const next = update.state.doc.toString();
              if (next !== latest.current.value) latest.current.onChange(next);
            }
          }),
        ],
      }),
    });
    editorRef.current = view;
    return () => {
      if (editorRef.current === view) editorRef.current = null;
      view.destroy();
    };
  }, [editorRef]);

  useEffect(() => {
    editorRef.current?.dispatch({
      effects: language.current.reconfigure(sql({ dialect: PostgreSQL, schema, defaultSchema: "public" })),
    });
  }, [editorRef, schema]);

  const editorAriaLabel = t("sql.editorAria");
  useEffect(() => {
    editorRef.current?.dispatch({
      effects: contentAttrs.current.reconfigure(
        EditorView.contentAttributes.of({ "aria-label": editorAriaLabel, spellcheck: "false" }),
      ),
    });
  }, [editorRef, editorAriaLabel]);

  useLayoutEffect(() => {
    const view = editorRef.current;
    if (!view || view.state.doc.toString() === value) return;
    view.dispatch({
      changes: { from: 0, to: view.state.doc.length, insert: value },
      annotations: Transaction.addToHistory.of(false),
    });
  }, [editorRef, value]);

  return <div ref={mount} className="overflow-hidden rounded-md border border-border bg-card" />;
}
