import { join } from "node:path"
import { closeSync, existsSync, openSync, unlinkSync } from "node:fs"

function clearStaleEndpoint(directory) {
  const lock = join(directory, "family-member", "active.lock")
  let descriptor
  try {
    if (existsSync(lock)) descriptor = openSync(lock, "r")
    unlinkSync(join(import.meta.dir, "page", "endpoint.js"))
  } catch (error) {
    if (!["ENOENT", "EBUSY", "EPERM", "EACCES", "UNKNOWN"].includes(error.code)) throw error
  } finally {
    if (descriptor !== undefined) closeSync(descriptor)
  }
}

export default async function family({ directory, magpie }) {
  if (!magpie || process.platform !== "win32" || process.arch !== "x64") return {}
  const exe = join(import.meta.dir, "family-member.exe")
  if (!existsSync(exe)) throw new Error("请安装已构建的 Windows x64 家庭组插件包")
  const start = () => {
    clearStaleEndpoint(directory)
    const child = Bun.spawn([exe, directory], {
      windowsHide: true, stdin: "pipe", stdout: "ignore", stderr: "ignore",
    })
    const timer = setInterval(async () => {
      try {
        child.stdin.write("alive\n")
        await child.stdin.flush()
      } catch {
        clearInterval(timer)
      }
    }, 2000)
    child.exited.then(code => {
      clearInterval(timer)
      if (code !== 0 && existsSync(exe)) setTimeout(start, 5000)
    })
  }
  start()
  return {}
}
