/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

// --wrap swizzle of @docusaurus/theme-classic DocCard/Heading/Icon. Upstream
// renders the span and its styles; this wrapper only swaps the icon it is
// given. The emoji a doc card shows (🗃 for a category, 📄 for a page, 🔗 for
// an external link, or the one a label starts with) becomes a stroke icon in
// the site's own style when it is one of those three; any other is passed on
// as given. The colour and alignment are in src/css/custom.css, on
// .theme-doc-card-icon.
//
// Depends on the three fallback emoji in upstream DocCard/index.js
// (getFallbackEmojiIcon). scripts/doc-card-icon.test.mjs reads them from the
// installed package and fails `make docs-build` if iconKind no longer maps
// one of them, so a Docusaurus upgrade that changes them is caught at build
// time. The test covers iconKind; scripts/check-doc-cards.mjs checks this
// file's output in the built pages.

import React, {type ReactNode} from 'react';
import Icon from '@theme-original/DocCard/Heading/Icon';
import type IconType from '@theme/DocCard/Heading/Icon';
import type {WrapperProps} from '@docusaurus/types';

import {iconKind, type IconKind} from './iconKind';

type Props = WrapperProps<typeof IconType>;

const stroke = {
  width: 22,
  height: 22,
  viewBox: '0 0 24 24',
  fill: 'none',
  stroke: 'currentColor',
  strokeWidth: 1.6,
  strokeLinecap: 'round',
  strokeLinejoin: 'round',
  'aria-hidden': true,
} as const;

const strokeIcons: Record<IconKind, ReactNode> = {
  folder: (
    <svg {...stroke}>
      <path d="M3 7.5A1.5 1.5 0 0 1 4.5 6H9l2 2h8.5A1.5 1.5 0 0 1 21 9.5v8a1.5 1.5 0 0 1-1.5 1.5h-15A1.5 1.5 0 0 1 3 17.5z" />
    </svg>
  ),
  page: (
    <svg {...stroke}>
      <path d="M7 3h7l5 5v12a1 1 0 0 1-1 1H7a1 1 0 0 1-1-1V4a1 1 0 0 1 1-1z" />
      <path d="M14 3v5h5" />
      <path d="M9 13h6M9 17h4" />
    </svg>
  ),
  external: (
    <svg {...stroke}>
      <path d="M14 4h6v6" />
      <path d="M20 4l-9 9" />
      <path d="M18 14v5a1 1 0 0 1-1 1H5a1 1 0 0 1-1-1V7a1 1 0 0 1 1-1h5" />
    </svg>
  ),
};

export default function IconWrapper(props: Props): ReactNode {
  const kind = iconKind(props.icon);
  return <Icon {...props} icon={kind ? strokeIcons[kind] : props.icon} />;
}
