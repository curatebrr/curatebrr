// biome-ignore-all lint/style/useComponentExportOnlyModules: Test helpers stay local because test files must not export.
import { useLayoutEffect, useState } from "react"
import { fireEvent, render, screen, within } from "@testing-library/react"
import { expect, test, vi } from "vitest"
import { Modal } from "@/components/ui-common"

function EscapeAfterCommit({ busy }: { busy: boolean }) {
  useLayoutEffect(() => {
    if (!busy) document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape" }))
  }, [busy])
  return null
}

function Harness({ busy, onClose }: { busy: boolean; onClose: () => void }) {
  return (
    <>
      <Modal title="T" busy={busy} onClose={onClose}>
        <button type="button">Action</button>
      </Modal>
      <EscapeAfterCommit busy={busy} />
    </>
  )
}

test("Modal accepts Escape immediately after busy clears", () => {
  const onClose = vi.fn()
  const { rerender } = render(<Harness busy onClose={onClose} />)
  fireEvent.keyDown(document, { key: "Escape" })
  expect(onClose).not.toHaveBeenCalled()
  rerender(<Harness busy={false} onClose={onClose} />)
  expect(onClose).toHaveBeenCalledTimes(1)
})

function SubmitDialog({ busy, removed }: { busy: boolean; removed: boolean }) {
  return (
    <Modal title="T" busy={busy} onClose={() => {}}>
      <fieldset disabled={busy}>{!(busy && removed) && <button type="button">Submit</button>}</fieldset>
    </Modal>
  )
}

test.each([false, true])(
  "Modal keeps focus in the dialog when busy disables the focused control, removed=%s",
  removed => {
    const { rerender } = render(<SubmitDialog busy={false} removed={removed} />)
    screen.getByRole("button", { name: "Submit" }).focus()
    rerender(<SubmitDialog busy removed={removed} />)
    expect(document.activeElement).toBe(screen.getByRole("dialog"))
  }
)

test.each([false, true])("Modal traps Tab from outside the dialog, shiftKey=%s", shiftKey => {
  render(
    <>
      <button type="button">Outside</button>
      <Modal title="T" onClose={vi.fn()}>
        <button type="button">First</button>
        <button type="button">Last</button>
      </Modal>
    </>
  )
  const buttons = within(screen.getByRole("dialog")).getAllByRole("button")
  screen.getByRole("button", { name: "Outside" }).focus()
  fireEvent.keyDown(document, { key: "Tab", shiftKey })
  expect(document.activeElement).toBe(shiftKey ? buttons.at(-1) : buttons[0])
})

function Stacked({
  top,
  onCloseLower,
  onCloseTop,
}: {
  top: boolean
  onCloseLower: () => void
  onCloseTop: () => void
}) {
  return (
    <>
      <Modal title="Lower" onClose={onCloseLower}>
        <button type="button">Lower first</button>
        <button type="button">Lower last</button>
      </Modal>
      {top && (
        <Modal title="Top" onClose={onCloseTop}>
          <button type="button">Top first</button>
          <button type="button">Top last</button>
        </Modal>
      )}
    </>
  )
}

test("stacked Modals: only the top dialog handles Escape", () => {
  const onCloseLower = vi.fn()
  const onCloseTop = vi.fn()
  render(<Stacked top onCloseLower={onCloseLower} onCloseTop={onCloseTop} />)
  fireEvent.keyDown(document, { key: "Escape" })
  expect(onCloseTop).toHaveBeenCalledTimes(1)
  expect(onCloseLower).not.toHaveBeenCalled()
})

test("stacked Modals: Tab inside the top dialog stays in the top dialog", () => {
  render(<Stacked top onCloseLower={vi.fn()} onCloseTop={vi.fn()} />)
  const first = screen.getByRole("button", { name: "Top first" })
  first.focus()
  expect(fireEvent.keyDown(document, { key: "Tab" })).toBe(true)
  expect(document.activeElement).toBe(first)
  screen.getByRole("button", { name: "Top last" }).focus()
  fireEvent.keyDown(document, { key: "Tab" })
  expect(document.activeElement).toBe(
    within(screen.getByRole("dialog", { name: "Top" })).getByRole("button", { name: "Close panel" })
  )
})

test("stacked Modals: closing the top dialog hands keys and focus back to the one beneath", () => {
  const onCloseLower = vi.fn()
  const { rerender } = render(<Stacked top={false} onCloseLower={onCloseLower} onCloseTop={vi.fn()} />)
  const lowerLast = screen.getByRole("button", { name: "Lower last" })
  lowerLast.focus()
  rerender(<Stacked top onCloseLower={onCloseLower} onCloseTop={vi.fn()} />)
  rerender(<Stacked top={false} onCloseLower={onCloseLower} onCloseTop={vi.fn()} />)
  expect(document.activeElement).toBe(lowerLast)
  expect(document.body.classList.contains("modalopen")).toBe(true)
  fireEvent.keyDown(document, { key: "Tab" })
  expect(document.activeElement).toBe(
    within(screen.getByRole("dialog", { name: "Lower" })).getByRole("button", { name: "Close panel" })
  )
  fireEvent.keyDown(document, { key: "Escape" })
  expect(onCloseLower).toHaveBeenCalledTimes(1)
})

test("stacked Modals: a Modal nested in another and mounted with it is the top one", () => {
  const onCloseOuter = vi.fn()
  const onCloseInner = vi.fn()
  render(
    <Modal title="Outer" onClose={onCloseOuter}>
      <Modal title="Inner" onClose={onCloseInner}>
        <button type="button">Inner action</button>
      </Modal>
    </Modal>
  )
  expect(screen.getByRole("dialog", { name: "Inner" }).contains(document.activeElement)).toBe(true)
  fireEvent.keyDown(document, { key: "Escape" })
  expect(onCloseInner).toHaveBeenCalledTimes(1)
  expect(onCloseOuter).not.toHaveBeenCalled()
})

test("stacked Modals: a lower Modal that remounts stays beneath the top one", () => {
  const onCloseLower = vi.fn()
  const onCloseTop = vi.fn()
  const stack = (key: string) => (
    <>
      <Modal key={key} title="Lower" onClose={onCloseLower}>
        <button type="button">Lower action</button>
      </Modal>
      <Modal title="Top" onClose={onCloseTop}>
        <button type="button">Top action</button>
      </Modal>
    </>
  )
  const { rerender } = render(stack("a"))
  rerender(stack("b"))
  fireEvent.keyDown(document, { key: "Escape" })
  expect(onCloseTop).toHaveBeenCalledTimes(1)
  expect(onCloseLower).not.toHaveBeenCalled()
})

function OpenerGoes() {
  const [open, setOpen] = useState(false)
  return (
    <>
      <Modal title="Lower" onClose={() => {}}>
        {!open && (
          <button type="button" onClick={() => setOpen(true)}>
            Open top
          </button>
        )}
      </Modal>
      {open && (
        <Modal title="Top" onClose={() => setOpen(false)}>
          <button type="button">Top action</button>
        </Modal>
      )}
    </>
  )
}

test("stacked Modals: closing the top hands focus to the dialog beneath when its opener is gone", () => {
  render(<OpenerGoes />)
  const opener = screen.getByRole("button", { name: "Open top" })
  opener.focus()
  fireEvent.click(opener)
  fireEvent.keyDown(document, { key: "Escape" })
  expect(screen.queryByRole("dialog", { name: "Top" })).toBeNull()
  expect(screen.getByRole("dialog", { name: "Lower" }).contains(document.activeElement)).toBe(true)
})

test("stacked Modals: a busy change on the lower Modal leaves focus in the top one", () => {
  const stack = (busy: boolean) => (
    <>
      <Modal title="Lower" busy={busy} onClose={vi.fn()}>
        <button type="button">Lower action</button>
      </Modal>
      <Modal title="Top" onClose={vi.fn()}>
        <button type="button">Top action</button>
      </Modal>
    </>
  )
  const { rerender } = render(stack(false))
  const topAction = screen.getByRole("button", { name: "Top action" })
  topAction.focus()
  rerender(stack(true))
  expect(document.activeElement).toBe(topAction)
})
