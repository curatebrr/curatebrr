// SPDX-License-Identifier: GPL-2.0-or-later

import type { ComponentProps } from "react"
import { cn } from "@/lib/utils"

export function Button({ className, type = "button", ...props }: ComponentProps<"button">) {
  return (
    <button
      type={type}
      data-slot="button"
      className={cn("inline-flex min-h-10 items-center justify-center rounded-md bg-foreground px-4 py-2 text-sm font-medium text-background transition-colors hover:bg-foreground/90 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-foreground disabled:pointer-events-none disabled:opacity-50", className)}
      {...props}
    />
  )
}
