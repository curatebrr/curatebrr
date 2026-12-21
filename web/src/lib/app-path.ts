export const appBase = document.querySelector("base")?.getAttribute("href") || "/"

export function appPath(path: string) {
  return appBase.slice(0, -1) + path
}
