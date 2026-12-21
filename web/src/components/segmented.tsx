export function Segmented<T extends string>({
  label,
  value,
  options,
  onChange,
  className,
}: {
  label: string
  value: T
  options: { value: T; name: string; off?: boolean; describedBy?: string }[]
  onChange: (value: T) => void
  className?: string
}) {
  return (
    <fieldset className={`stats-seg${className ? ` ${className}` : ""}`} aria-label={label}>
      {options.map(option => (
        <button
          key={option.value}
          type="button"
          className="btn"
          aria-pressed={option.value === value}
          disabled={option.off}
          aria-describedby={option.off ? option.describedBy : undefined}
          onClick={() => onChange(option.value)}
        >
          {option.name}
        </button>
      ))}
    </fieldset>
  )
}
