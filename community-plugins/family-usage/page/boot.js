const statusBox = document.getElementById("shell-status")
const notice = document.getElementById("notice")
const frame = document.getElementById("panel-frame")
const retryBtn = document.getElementById("retry")
const MAX_ATTEMPTS = 12
const RECONNECT_MAX_ATTEMPTS = 24
const RECONNECT_COOLDOWN_MS = 3000
let runConnect = null
if (retryBtn) retryBtn.onclick = () => { if (runConnect) runConnect() }

const ENDPOINT_RE = /^http:\/\/127\.0\.0\.1:\d+\/#([a-f0-9]{64})$/
const LOOPBACK_HOSTS = new Set(["127.0.0.1", "localhost", "wails.localhost"])

function reconnectDelayMs(step) {
  if (step <= 2) return 500
  if (step <= 5) return 750
  if (step <= 10) return 1000
  return 1500
}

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
  let lastRawEndpoint = ""
  let lastReconnectAt = 0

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

  const resetFrameForStatus = message => {
    frameMounted = false
    panelOrigin = ""
    frame.onload = null
    frame.hidden = true
    frame.src = "about:blank"
    notice.textContent = message
    statusBox.hidden = false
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
    if (msg.type === "reconnect") {
      const now = Date.now()
      if (connecting || (lastReconnectAt > 0 && now - lastReconnectAt < RECONNECT_COOLDOWN_MS)) return
      lastReconnectAt = now
      const staleEndpoint = lastRawEndpoint
      const reason = typeof msg.reason === "string" ? msg.reason : ""
      resetFrameForStatus("本机家庭组插件连接已断开，正在自动重连…")
      connect({ isReconnect: true, staleEndpoint, reason })
      return
    }
    if (msg.type === "error") {
      const message = typeof msg.message === "string" && msg.message.trim()
        ? msg.message.trim()
        : "面板发生未知异常"
      if (typeof console !== "undefined" && typeof console.error === "function") {
        console.error("[family-usage-boot]", message)
      }
      if (msg.fatal === false) return
      resetFrameForStatus(`家庭组面板遇到异常：${message}。请点击「重新连接」重试。`)
      if (retryBtn) {
        retryBtn.disabled = false
        retryBtn.textContent = "重新连接"
      }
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

  const connect = async (opts = {}) => {
    if (connecting) return
    connecting = true
    const isReconnect = !!opts.isReconnect
    const staleEndpoint = isReconnect && typeof opts.staleEndpoint === "string" ? opts.staleEndpoint : ""
    const maxAttempts = isReconnect ? RECONNECT_MAX_ATTEMPTS : MAX_ATTEMPTS
    if (retryBtn) {
      retryBtn.disabled = true
      retryBtn.textContent = `${isReconnect ? "重连中" : "连接中"} (1/${maxAttempts})…`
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

      for (let attempt = 0; attempt < maxAttempts; attempt++) {
        const step = attempt + 1
        notice.textContent = isReconnect
          ? `插件连接已中断，正在自动重连（第 ${step}/${maxAttempts} 次尝试）…`
          : `正在连接本机家庭组插件（第 ${step}/${maxAttempts} 次尝试）…`
        if (retryBtn) retryBtn.textContent = `${isReconnect ? "重连中" : "连接中"} (${step}/${maxAttempts})…`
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
        if (match && (!staleEndpoint || rawEndpoint !== staleEndpoint)) {
          const panelUrl = serviceBase ? `${serviceBase}#${match[1]}` : rawEndpoint
          try {
            panelOrigin = new URL(panelUrl, location.href).origin
          } catch {
            notice.textContent = "插件地址无效，请重试。"
            return
          }
          lastRawEndpoint = rawEndpoint
          notice.textContent = "已连接，正在打开家庭组面板…"
          frameMounted = true
          frame.onload = syncStateToPanel
          frame.src = panelUrl
          frame.hidden = false
          statusBox.hidden = true
          return
        }
        if (step < maxAttempts) {
          const delay = isReconnect ? reconnectDelayMs(step) : 750
          await new Promise(resolve => setTimeout(resolve, delay))
        }
      }
      notice.textContent = isReconnect
        ? "未能自动重连到本机家庭组插件。请点击「重新连接」或重新打开家庭组面板。"
        : "插件进程未就绪。请检查 Windows x64 插件是否已启用、目录可写、Magpie 插件运行时是否已就绪。"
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
