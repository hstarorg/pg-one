export function BrandLogo({ size = 30 }: { size?: number }) {
  return (
    <span className="brand-lockup">
      <svg
        width={size}
        height={size}
        viewBox="0 0 32 32"
        fill="none"
        aria-hidden="true"
        className="shrink-0"
      >
        <rect width="32" height="32" rx="7.5" fill="var(--primary)" />
        <rect
          x="0.75"
          y="0.75"
          width="30.5"
          height="30.5"
          rx="6.75"
          stroke="#FFFFFF"
          strokeOpacity="0.16"
          strokeWidth="1.5"
        />
        {/* Three PostgreSQL data/catalog/backup tiers */}
        <rect x="6.5" y="8" width="9.5" height="3.6" rx="1.8" fill="#FFFFFF" fillOpacity="0.95" />
        <rect x="6.5" y="14.2" width="9.5" height="3.6" rx="1.8" fill="#FFFFFF" fillOpacity="0.7" />
        <rect x="6.5" y="20.4" width="9.5" height="3.6" rx="1.8" fill="#FFFFFF" fillOpacity="0.45" />
        {/* Monolith "1" — unified single control plane */}
        <path d="M18.5 10.6L21.75 8H24.8V24H20.9V12.5L18.5 14.2V10.6Z" fill="#FFFFFF" />
      </svg>
      <span className="brand-wordmark">
        PG<span className="brand-wordmark-accent">One</span>
      </span>
    </span>
  );
}
