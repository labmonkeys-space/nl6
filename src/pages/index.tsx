/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

import React from 'react';
import Layout from '@theme/Layout';
import useDocusaurusContext from '@docusaurus/useDocusaurusContext';
import Landing from '@site/src/components/Landing';

// Homepage — replaces the default doc-index at `/` (the docs preset has
// `routeBasePath: '/'`, but `src/pages/index.tsx` wins for the exact `/`
// route and Docusaurus emits the rest of the docs under their own slugs).
export default function Home(): React.JSX.Element {
  const {siteConfig} = useDocusaurusContext();
  return (
    <Layout
      title={siteConfig.title}
      description={siteConfig.tagline}
    >
      <Landing />
    </Layout>
  );
}
