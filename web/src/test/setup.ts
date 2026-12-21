import { cleanup } from "@testing-library/react"
import { afterEach, vi } from "vitest"

// TanStack Router resets scroll on navigation; jsdom does not implement it.
window.scrollTo = vi.fn()
HTMLElement.prototype.scrollTo = vi.fn()
HTMLElement.prototype.scrollIntoView = vi.fn()

afterEach(cleanup)
