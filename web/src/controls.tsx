import { Children, cloneElement, isValidElement, useId } from 'react'
import type { ReactElement, ReactNode } from 'react'

/* Small form controls shared by App.tsx settings sections and the
   backup tab. Moved verbatim from App.tsx. */
export function Field({ label, children }: { label: string; children: ReactNode }) {
  const id = useId()
  const linked = Children.map(children, (child) => {
    if (!isValidElement(child) || !['input', 'textarea', 'select'].includes(String(child.type))) return child
    const element = child as ReactElement<{ id?: string }>
    return cloneElement(element, { id: element.props.id || id })
  })
  return <div className="field"><label htmlFor={id}>{label}</label><div className="input-shell">{linked}</div></div>
}
export function Segmented({ value, options, onChange }: { value: string; options: readonly (readonly [string, string])[]; onChange: (value: string) => void }) { return <div className="segmented">{options.map(([key, label]) => <button type="button" className={value === key ? 'active' : ''} key={key} onClick={() => onChange(key)}>{label}</button>)}</div> }
export function ToggleRow({ title, icon, checked, onChange }: { title: string; icon: ReactNode; checked: boolean; onChange: (checked: boolean) => void }) { return <label className="toggle-row"><span>{icon}</span><b>{title}</b><input type="checkbox" checked={checked} onChange={(event) => onChange(event.target.checked)} /><i className="toggle"><em /></i></label> }
