import { Component } from 'react'
import type { ErrorInfo, ReactNode } from 'react'
import { AlertTriangle, Copy, RotateCcw } from 'lucide-react'

/* Last-resort render guard: a single component throw must never white-screen
   the whole console. The fallback keeps the error message on screen so the
   user can copy it into a bug report, and offers a plain reload. */
export default class ErrorBoundary extends Component<{ children: ReactNode }, { error: Error | null; copied: boolean }> {
  state: { error: Error | null; copied: boolean } = { error: null, copied: false }

  static getDerivedStateFromError(error: Error) {
    return { error, copied: false }
  }

  componentDidCatch(error: Error, info: ErrorInfo) {
    console.error('CDT-Monitor UI crash:', error, info.componentStack)
  }

  render() {
    const { error, copied } = this.state
    if (!error) return this.props.children
    const detail = `${error.name}: ${error.message}`
    return (
      <main className="fatal-error" role="alert">
        <div className="fatal-error__card">
          <span className="fatal-error__icon"><AlertTriangle size={22} /></span>
          <h1>页面出错了</h1>
          <p>界面渲染时遇到了意外错误，数据没有丢失。可以先刷新页面恢复；如果反复出现，请把下面的错误信息附在反馈里。</p>
          <code className="fatal-error__detail">{detail}</code>
          <div className="fatal-error__actions">
            <button type="button" className="button button--primary" onClick={() => window.location.reload()}><RotateCcw />刷新页面</button>
            <button
              type="button"
              className="button button--secondary"
              onClick={() => {
                void navigator.clipboard?.writeText(detail).then(() => this.setState({ copied: true })).catch(() => {})
              }}
            ><Copy />{copied ? '已复制' : '复制错误信息'}</button>
          </div>
        </div>
      </main>
    )
  }
}
