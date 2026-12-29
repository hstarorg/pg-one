import * as React from "react"
import { cn } from "cn"

const BADGE_VARIANTS = {
  default: "border-primary/20 bg-accent text-primary",
  ok: "border-[#a9d5ba] bg-[#edf8f1] text-[#1b6539]",
  warn: "border-[#d9c99e] bg-[#fdf9ec] text-[#6e5314]",
  error: "border-[#e3b2b9] bg-[#fcf0f1] text-[#812231]",
  neutral: "border-border bg-muted text-muted-foreground",
  mono: "border-border bg-[#fbfbf9] font-mono font-medium text-muted-foreground",
} as const

export type BadgeVariant = keyof typeof BADGE_VARIANTS

function Badge({
  className,
  variant = "neutral",
  ...props
}: React.ComponentProps<"span"> & { variant?: BadgeVariant }) {
  return (
    <span
      data-slot="badge"
      className={cn(
        "inline-flex shrink-0 items-center gap-1 rounded border px-2 py-0.5 text-[11px] font-semibold leading-tight whitespace-nowrap",
        BADGE_VARIANTS[variant],
        className
      )}
      {...props}
    />
  )
}

export { Badge }
