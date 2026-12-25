const notice = document.getElementById("notice")
const retry = document.getElementById("retry")
const MAX_ATTEMPTS = 12
let connecting = false

async function connect() {
  if (connecting) return
  connecting = true
  if (retry) {
    retry.disabled = true
    retry.textContent = `连接中 (1/${MAX_ATTEMPTS})…`
  }
  try {
    if (!["127.0.0.1", "localhost", "wails.localhost"].includes(location.hostname)) {
      notice.textContent = "请在本机 Windows 版 Magpie 打开家庭组。"
      return
    }
    for (let attempt = 0; attempt < MAX_ATTEMPTS; attempt++) {
      const step = attempt + 1
      notice.textContent = `正在连接本机家庭组插件（第 ${step}/${MAX_ATTEMPTS} 次尝试）…`
      if (retry) retry.textContent = `连接中 (${step}/${MAX_ATTEMPTS})…`
      await new Promise(resolve => {
        const script = document.createElement("script")
        script.src = `endpoint.js?time=${Date.now()}`
        script.onload = script.onerror = resolve
        document.head.appendChild(script)
      })
      if (/^http:\/\/127\.0\.0\.1:\d+\/#[a-f0-9]{64}$/.test(globalThis.familyPanel)) {
        notice.textContent = "已连接，正在打开家庭组面板…"
        location.replace(globalThis.familyPanel)
        return
      }
      if (step < MAX_ATTEMPTS) {
        await new Promise(resolve => setTimeout(resolve, 750))
      }
    }
    notice.textContent = "插件进程未就绪。请检查 Windows x64 插件是否已启用、目录可写、Magpie 插件运行时是否已就绪。"
  } finally {
    connecting = false
    if (retry) {
      retry.disabled = false
      retry.textContent = "重新连接"
    }
  }
}

if (retry) retry.onclick = () => connect()
magpie.ready.then(() => connect())
