import * as React from "react"
import { cva, type VariantProps } from "class-variance-authority"
import { cn } from "cn"

const badgeVariants = cva(
  "inline-flex shrink-0 items-center gap-1 rounded border px-2 py-0.5 text-[11px] font-semibold leading-tight whitespace-nowrap",
  {
    variants: {
      variant: {
        default: "border-primary/20 bg-accent text-primary",
        ok: "border-[#a9d5ba] bg-[#edf8f1] text-[#1b6539]",
        warn: "border-[#d9c99e] bg-[#fdf9ec] text-[#6e5314]",
        error: "border-[#e3b2b9] bg-[#fcf0f1] text-[#812231]",
        neutral: "border-border bg-muted text-muted-foreground",
        mono: "border-border bg-[#fbfbf9] font-mono font-medium text-muted-foreground",
      },
    },
    defaultVariants: {
      variant: "neutral",
    },
  }
)

function Badge({
  className,
  variant,
  ...props
}: React.ComponentProps<"span"> & VariantProps<typeof badgeVariants>) {
  return (
    <span
      data-slot="badge"
      className={cn(badgeVariants({ variant }), className)}
      {...props}
    />
  )
}

export { Badge, badgeVariants }
