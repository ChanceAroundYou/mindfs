import { fileOptionStyle } from "./fileMenuStyles";
import React from "react";
export function FileTreeAppearanceOptions({ open, options, value, onChange, closeMenus, t }: any) {
 if (!open) return null; return <>{options.map((option: any) => { const active=option.value===value; return <button key={option.value} type="button" onClick={()=>{onChange(option.value);closeMenus();}} style={fileOptionStyle(active)}><span>{t(option.labelKey)}</span><span style={{fontSize:"11px",opacity:active?1:0}}>✓</span></button>;})}</>;
}
