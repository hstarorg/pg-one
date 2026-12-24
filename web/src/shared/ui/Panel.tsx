import { useId, type ReactNode } from "react";

export function Panel({ title, children }: { title: string; children: ReactNode }) {
  const id = useId();

  return (
    <section className="panel" aria-labelledby={id} role="region">
      <h1 id={id}>{title}</h1>
      {children}
    </section>
  );
}
