const notice = document.getElementById("notice")
document.getElementById("retry").onclick = () => location.reload()

function isExplicitlyNonWindows() {
  const uaPlatform = typeof navigator !== "undefined" && navigator.userAgentData && typeof navigator.userAgentData.platform === "string"
    ? navigator.userAgentData.platform
    : ""
  const platform = typeof navigator !== "undefined" && typeof navigator.platform === "string" ? navigator.platform : ""
  const ua = typeof navigator !== "undefined" && typeof navigator.userAgent === "string" ? navigator.userAgent : ""
  const combined = [uaPlatform, platform, ua].filter(Boolean).join(" ")
  if (!combined) return false
  if (/windows|win32|win64|wow64/i.test(combined)) return false
  return /(mac|darwin|linux|android|iphone|ipad|ipod|cros|freebsd|openbsd|netbsd)/i.test(combined)
}

magpie.ready.then(async () => {
  if (!["127.0.0.1", "localhost", "wails.localhost"].includes(location.hostname)) {
    notice.textContent = "请在本机 Windows 版 Magpie 打开家庭组。"
    return
  }
  if (isExplicitlyNonWindows()) {
    notice.textContent = "当前家庭组插件仅支持 Windows x64 平台。"
    return
  }
  let activeScript = null
  const removeActiveScript = () => {
    if (activeScript) {
      activeScript.onload = activeScript.onerror = null
      activeScript.remove()
      activeScript = null
    }
  }
  for (let attempt = 0; attempt < 12; attempt++) {
    removeActiveScript()
    await new Promise(resolve => {
      const script = document.createElement("script")
      activeScript = script
      script.src = `endpoint.js?time=${Date.now()}`
      script.onload = script.onerror = resolve
      document.head.appendChild(script)
    })
    removeActiveScript()
    if (/^http:\/\/127\.0\.0\.1:\d+\/#[a-f0-9]{64}$/.test(globalThis.familyPanel)) {
      location.replace(globalThis.familyPanel)
      return
    }
    if (attempt < 11) {
      await new Promise(resolve => setTimeout(resolve, 750))
    }
  }
  notice.textContent = "插件进程未就绪。请检查 Windows x64 插件是否已启用、目录可写、Magpie 插件运行时是否已就绪。"
})
