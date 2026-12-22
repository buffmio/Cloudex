// Copyright 2026 buffmio
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

import { useId } from 'react';
import type { CloudProvider } from '../../lib/capabilities';

export interface ProviderMarkProps {
  provider: CloudProvider;
  label?: string;
  subtitle?: string;
  subtitleTitle?: string;
  subtitleClassName?: string;
  className?: string;
}

const DEFAULT_PROVIDER_LABELS: Record<CloudProvider, string> = {
  aws: 'AWS',
  azure: 'Azure',
  google: 'GCP',
};

function AwsLogoSvg() {
  return (
    <svg
      width="18"
      height="18"
      viewBox="0 0 24 24"
      fill="none"
      aria-hidden="true"
      className="shrink-0"
    >
      {/* Official AWS lowercase geometric "aws" wordmark (#232F3E) */}
      <path
        fillRule="evenodd"
        clipRule="evenodd"
        d="M7.5 11.1c0 .4.1.7.3 1l-1.05.35c-.25-.3-.4-.6-.45-.9-.55.6-1.3.9-2.2.9-1.2 0-1.9-.8-1.9-1.9 0-1.35 1.1-2.15 2.9-2.15h1.1v-.5c0-1-.6-1.6-1.6-1.6-.7 0-1.3.25-1.9.55l-.3-1.1c.7-.5 1.6-.8 2.5-.8 1.7 0 2.6 1 2.6 2.85v3.25Zm-1.3-1.65h-1c-1.2 0-1.7.4-1.7 1.1 0 .6.5.9 1.1.9.9 0 1.6-.6 1.6-1.55v-.45Z"
        fill="#232F3E"
      />
      <path
        d="M10 12.35 8.4 5.15h1.35l1.05 5.4 1.05-5.4h1.2l1.05 5.4 1.05-5.4h1.3l-1.6 7.2H13.5l-1.05-5.1-1.05 5.1H10Z"
        fill="#232F3E"
      />
      <path
        d="M19.3 12.45c-.9 0-1.7-.3-2.2-.6l.3-1.1c.6.4 1.3.6 2 .6.8 0 1.2-.3 1.2-.9 0-.6-.5-.9-1.4-1.2-1.3-.5-2-1.1-2-2.2 0-1.3 1-2.1 2.5-2.1.8 0 1.5.2 1.9.5l-.3 1.1c-.5-.3-1-.5-1.7-.5-.7 0-1.1.3-1.1.8 0 .5.4.8 1.4 1.2 1.3.5 2 1.1 2 2.2 0 1.4-1 2.2-2.6 2.2Z"
        fill="#232F3E"
      />
      {/* Official sweeping AWS orange smile and curved arrowhead (#FF9900) */}
      <path
        d="M19.9 15.5c-4.7 3.35-11.8 3.7-17.9-.65-.25-.25 0-.7.4-.45 5.6 3.35 12.4 3.25 17.05.4.5-.3.9.4.45.7Z"
        fill="#FF9900"
      />
      <path
        d="M21.3 14.05c-1.05-.15-2.3-.05-3.1.25-.2.1-.2.3 0 .3 1-.1 2.4-.1 2.8.4.4.5-.1 1.85-.65 2.85-.1.2.1.3.3.1 1.1-1 1.9-2.8 1.5-3.6-.1-.2-.45-.25-.85-.3Z"
        fill="#FF9900"
      />
    </svg>
  );
}

function AzureLogoSvg() {
  const uid = useId();
  const leftGradId = `azure-left-${uid}`;
  const rightGradId = `azure-right-${uid}`;

  return (
    <svg
      width="18"
      height="18"
      viewBox="0 0 24 24"
      fill="none"
      aria-hidden="true"
      className="shrink-0"
    >
      <defs>
        <linearGradient
          id={leftGradId}
          x1="11.3"
          y1="21.96"
          x2="5.4"
          y2="2.04"
          gradientUnits="userSpaceOnUse"
        >
          <stop offset="0" stopColor="#114A8B" />
          <stop offset="1" stopColor="#0669BC" />
        </linearGradient>
        <linearGradient
          id={rightGradId}
          x1="13.2"
          y1="2.04"
          x2="18.6"
          y2="21.96"
          gradientUnits="userSpaceOnUse"
        >
          <stop offset="0" stopColor="#3CCBF4" />
          <stop offset="1" stopColor="#2892DF" />
        </linearGradient>
      </defs>
      {/* Subtle diagonal fold crease behind the right ribbon */}
      <path
        d="M17.562 14.933H10.39a.458.458 0 0 0-.313.794l6.395 5.964a.996.996 0 0 0 .679.269h4.413Z"
        fill="#0078D4"
      />
      {/* Left sweeping Fluent ribbon facet */}
      <path
        d="M8.481 2.041h6.249L8.241 21.285a.992.992 0 0 1-.94.675H2.436a.989.989 0 0 1-.936-1.309L7.542 2.715a.992.992 0 0 1 .939-.674Z"
        fill={`url(#${leftGradId})`}
      />
      {/* Right sweeping bright-blue folded ribbon facet */}
      <path
        d="M14.73 2.041H8.481a.992.992 0 0 1 .94.674l7.051 18.976a.996.996 0 0 0 .679.269h4.413a.989.989 0 0 0 .936-1.309L15.67 2.715a.992.992 0 0 0-.94-.674Z"
        fill={`url(#${rightGradId})`}
      />
    </svg>
  );
}

function GoogleCloudLogoSvg() {
  return (
    <svg
      width="18"
      height="18"
      viewBox="0 0 24 24"
      fill="none"
      aria-hidden="true"
      className="shrink-0"
    >
      {/* Top-left / top arch (#EA4335) */}
      <path
        d="M5.51 10.251a6.2 6.2 0 0 1 10.574-4.035l-2.051 2.051a3.3 3.3 0 0 0-5.628 2.147 2.9 2.9 0 0 1-.753 1.792Z"
        fill="#EA4335"
      />
      {/* Top-right & right curve (#4285F4) */}
      <path
        d="M16.084 6.216A6.2 6.2 0 0 1 17.9 10.601 4.5 4.5 0 0 1 18 19.6v-2.9a1.6 1.6 0 0 0-.036-3.2A2.9 2.9 0 0 1 15 10.601a3.3 3.3 0 0 0-.967-2.334Z"
        fill="#4285F4"
      />
      {/* Bottom bar & lower-left curve (#34A853) */}
      <path
        d="M18 19.6H6.2a4.7 4.7 0 0 1-3.323-1.377l2.05-2.05A1.8 1.8 0 0 0 6.2 16.7H18Z"
        fill="#34A853"
      />
      {/* Left arch (#FBBC05) */}
      <path
        d="M2.877 18.223A4.7 4.7 0 0 1 5.51 10.251l2.142 1.955a2.9 2.9 0 0 1-1.716.914 1.8 1.8 0 0 0-1.009 3.053Z"
        fill="#FBBC05"
      />
    </svg>
  );
}

function renderProviderSvg(provider: CloudProvider) {
  switch (provider) {
    case 'aws':
      return <AwsLogoSvg />;
    case 'azure':
      return <AzureLogoSvg />;
    case 'google':
      return <GoogleCloudLogoSvg />;
  }
}

/**
 * Crisp inline SVG vector mark for AWS, Azure, or GCP paired with an account or vendor label.
 * When `subtitle` is provided, renders a media-object stack so both text lines share the same left edge and baseline rhythm.
 */
export function ProviderMark({
  provider,
  label,
  subtitle,
  subtitleTitle,
  subtitleClassName = '',
  className = '',
}: ProviderMarkProps) {
  const displayLabel = label ?? DEFAULT_PROVIDER_LABELS[provider];

  if (subtitle !== undefined) {
    return (
      <div
        data-provider={provider}
        className={[
          'inline-flex items-center gap-2.5 min-w-0 max-w-full align-middle',
          className,
        ]
          .filter(Boolean)
          .join(' ')}
      >
        {renderProviderSvg(provider)}
        <div className="min-w-0 flex flex-col">
          {displayLabel !== '' && (
            <span
              className="text-[13px] font-medium leading-[18px] text-[var(--color-ink)] truncate"
              title={displayLabel}
            >
              {displayLabel}
            </span>
          )}
          <span
            className={[
              'mt-0.5 text-[12px] leading-4 tabular-nums text-[var(--color-ink-muted)] truncate',
              subtitleClassName,
            ]
              .filter(Boolean)
              .join(' ')}
            title={subtitleTitle ?? subtitle}
          >
            {subtitle}
          </span>
        </div>
      </div>
    );
  }

  return (
    <span
      data-provider={provider}
      className={[
        'inline-flex items-center gap-2 min-w-0 max-w-full text-[13px] font-medium leading-[18px] text-[var(--color-ink)] whitespace-nowrap',
        className,
      ]
        .filter(Boolean)
        .join(' ')}
    >
      {renderProviderSvg(provider)}
      {displayLabel !== '' && (
        <span className="truncate" title={displayLabel}>
          {displayLabel}
        </span>
      )}
    </span>
  );
}
