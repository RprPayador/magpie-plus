const statusBox = document.getElementById("shell-status")
const notice = document.getElementById("notice")
const frame = document.getElementById("panel-frame")
const retryBtn = document.getElementById("retry")
const MAX_ATTEMPTS = 12
let runConnect = null
if (retryBtn) retryBtn.onclick = () => { if (runConnect) runConnect() }

const ENDPOINT_RE = /^http:\/\/127\.0\.0\.1:\d+\/#([a-f0-9]{64})$/
const LOOPBACK_HOSTS = new Set(["127.0.0.1", "localhost", "wails.localhost"])

function parseServiceBase(raw) {
  if (typeof raw !== "string" || !raw.trim()) return ""
  try {
    const url = new URL(raw.trim(), location.href)
    if (url.protocol !== "http:" && url.protocol !== "https:") return ""
    url.hash = ""
    return url.href
  } catch {
    return ""
  }
}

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

magpie.ready.then(async initialTheme => {
  let latestTheme = initialTheme || magpie.theme || null
  let latestVisible = magpie.visible !== false
  let panelOrigin = ""
  let frameMounted = false
  let connecting = false

  const postToPanel = payload => {
    if (!frameMounted || !frame.contentWindow) return
    const targetOrigin = window.origin === "null" ? "*" : panelOrigin
    if (!targetOrigin) return
    frame.contentWindow.postMessage({ familyBridge: 1, ...payload }, targetOrigin)
  }

  const syncStateToPanel = () => {
    if (latestTheme) postToPanel({ type: "theme", theme: latestTheme })
    postToPanel({ type: "visibility", visible: latestVisible })
  }

  magpie.onTheme(theme => {
    latestTheme = theme
    postToPanel({ type: "theme", theme })
  })

  magpie.onVisibility(visible => {
    latestVisible = visible !== false
    postToPanel({ type: "visibility", visible: latestVisible })
  })

  window.addEventListener("message", event => {
    if (!frameMounted || event.source !== frame.contentWindow) return
    if (event.origin !== "null" && event.origin !== panelOrigin) return
    const msg = event.data
    if (!msg || typeof msg !== "object" || msg.familyBridge !== 1) return
    if (msg.type === "ready") {
      syncStateToPanel()
      return
    }
    if (msg.type === "error") {
      const message = typeof msg.message === "string" && msg.message.trim()
        ? msg.message.trim()
        : "The page hit an error"
      Promise.reject(new Error(message))
    }
  })

  const serviceBase = parseServiceBase(magpie.service)
  let activeScript = null
  const removeActiveScript = () => {
    if (activeScript) {
      activeScript.onload = activeScript.onerror = null
      activeScript.remove()
      activeScript = null
    }
  }

  const connect = async () => {
    if (connecting) return
    connecting = true
    if (retryBtn) {
      retryBtn.disabled = true
      retryBtn.textContent = `连接中 (1/${MAX_ATTEMPTS})…`
    }
    try {
      if (!serviceBase && !LOOPBACK_HOSTS.has(location.hostname)) {
        notice.textContent = "请在本机 Windows 版 Magpie 打开家庭组。"
        return
      }
      if (!serviceBase && isExplicitlyNonWindows()) {
        notice.textContent = "当前家庭组插件仅支持 Windows x64 平台。"
        return
      }

      for (let attempt = 0; attempt < MAX_ATTEMPTS; attempt++) {
        const step = attempt + 1
        notice.textContent = `正在连接本机家庭组插件（第 ${step}/${MAX_ATTEMPTS} 次尝试）…`
        if (retryBtn) retryBtn.textContent = `连接中 (${step}/${MAX_ATTEMPTS})…`
        removeActiveScript()
        globalThis.familyPanel = ""
        await new Promise(resolve => {
          const script = document.createElement("script")
          activeScript = script
          script.src = `endpoint.js?time=${Date.now()}`
          script.onload = script.onerror = resolve
          document.head.appendChild(script)
        })
        removeActiveScript()
        const rawEndpoint = typeof globalThis.familyPanel === "string" ? globalThis.familyPanel : ""
        const match = ENDPOINT_RE.exec(rawEndpoint)
        if (match) {
          const panelUrl = serviceBase ? `${serviceBase}#${match[1]}` : rawEndpoint
          try {
            panelOrigin = new URL(panelUrl, location.href).origin
          } catch {
            notice.textContent = "插件地址无效，请重试。"
            return
          }
          notice.textContent = "已连接，正在打开家庭组面板…"
          frameMounted = true
          frame.onload = syncStateToPanel
          frame.src = panelUrl
          frame.hidden = false
          statusBox.hidden = true
          return
        }
        if (step < MAX_ATTEMPTS) {
          await new Promise(resolve => setTimeout(resolve, 750))
        }
      }
      notice.textContent = "插件进程未就绪。请检查 Windows x64 插件是否已启用、目录可写、Magpie 插件运行时是否已就绪。"
    } finally {
      connecting = false
      if (retryBtn) {
        retryBtn.disabled = false
        retryBtn.textContent = "重新连接"
      }
    }
  }

  runConnect = connect
  await connect()
})
