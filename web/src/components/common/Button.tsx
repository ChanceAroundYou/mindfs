import React from "react";

export type ButtonVariant = "primary" | "secondary" | "ghost" | "danger";

type ButtonProps = React.ButtonHTMLAttributes<HTMLButtonElement> & {
  variant?: ButtonVariant;
  icon?: React.ReactNode;
};

/** 统一的小尺寸按钮：同一高度、圆角与间距，图标与文字共用一套布局。 */
export function Button({
  variant = "secondary",
  icon,
  children,
  className,
  ...props
}: ButtonProps): React.ReactElement {
  const classes = ["mindfs-button", `mindfs-button--${variant}`, className].filter(Boolean).join(" ");
  return (
    <button {...props} className={classes}>
      {icon ? <span className="mindfs-button__icon">{icon}</span> : null}
      {children ? <span>{children}</span> : null}
    </button>
  );
}

type IconButtonProps = Omit<ButtonProps, "children" | "icon"> & {
  label: string;
  icon: React.ReactNode;
};

/** 方形图标按钮；label 同时用于 tooltip 与读屏。 */
export function IconButton({ label, icon, className, ...props }: IconButtonProps): React.ReactElement {
  const classes = ["mindfs-button", "mindfs-button--ghost", "mindfs-button--icon", className]
    .filter(Boolean)
    .join(" ");
  return (
    <button {...props} type={props.type || "button"} className={classes} aria-label={label} title={label}>
      <span className="mindfs-button__icon">{icon}</span>
    </button>
  );
}