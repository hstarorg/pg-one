import { useId, type ReactNode } from "react";
import { Card } from "./card";

export function Panel({ title, children }: { title: string; children: ReactNode }) {
  const id = useId();

  return (
    <Card className="panel" aria-labelledby={id} role="region">
      <h1 id={id}>{title}</h1>
      {children}
    </Card>
  );
}
