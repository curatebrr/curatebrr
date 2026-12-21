import { useOutsideSources } from "@/lib/outside-sources"
import { type ReactNode, useRef, useLayoutEffect, useState } from "react"
export function Poster({
  data,
  children,
  shelf,
  musicUrl,
  square = !!musicUrl,
}: {
  data: { title: string; posterUrl?: string }
  children?: ReactNode
  shelf?: "lead" | "visible"
  musicUrl?: string
  square?: boolean
}) {
  const art = Array.from(data.title).reduce((sum, char) => sum + char.charCodeAt(0), 0) % 5
  const [loadedUrl, setLoadedUrl] = useState<string>()
  const [failed, setFailed] = useState<string[]>([])
  const { image: permitted } = useOutsideSources()
  const image = [musicUrl, data.posterUrl].map(permitted).find(url => url && !failed.includes(url))
  // Native lazy loading can fetch a whole horizontal shelf. Keep the card and link
  // in place, but only start the image once the poster enters its visible strip.
  const frame = useRef<HTMLDivElement>(null)
  const [ready, setReady] = useState(() => shelf !== "visible" || typeof IntersectionObserver === "undefined")
  useLayoutEffect(() => {
    if (ready || !image || !frame.current) return
    const rect = frame.current.getBoundingClientRect()
    const strip = frame.current.closest(".home-strip")?.getBoundingClientRect()
    const left = Math.max(strip?.left ?? 0, 0)
    const right = Math.min(strip?.right ?? innerWidth, innerWidth)
    if (rect.width && rect.left < right && rect.right > left && rect.top < innerHeight && rect.bottom > 0) {
      setReady(true)
      return
    }
    const observer = new IntersectionObserver(
      entries => {
        if (entries.some(entry => entry.isIntersecting)) setReady(true)
      },
      { rootMargin: "120px 0px" }
    )
    observer.observe(frame.current)
    return () => observer.disconnect()
  }, [ready, image])
  return (
    <div ref={frame} className={`catalog-poster art-${art}${image ? " has-art" : ""}${square ? " square" : ""}`}>
      {(!image || loadedUrl !== image) && (
        <div className="poster-title" aria-hidden={image ? true : undefined}>
          {data.title}
        </div>
      )}
      {image && ready && (
        <img
          className="poster-image"
          src={image}
          alt={`${data.title} poster`}
          loading={shelf ? "eager" : "lazy"}
          fetchPriority={shelf === "lead" ? "high" : "auto"}
          onLoad={() => setLoadedUrl(image)}
          onError={() => setFailed(previous => [...previous, image])}
        />
      )}
      {children}
    </div>
  )
}
