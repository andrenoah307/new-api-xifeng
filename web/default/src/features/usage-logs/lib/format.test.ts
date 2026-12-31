/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <https://www.gnu.org/licenses/>.

For commercial licensing, please contact support@quantumnous.com
*/

import assert from 'node:assert/strict'
import { describe, test } from 'node:test'
import type { TFunction } from 'i18next'

import { formatLogQuota } from '@/lib/format'

import {
  getTieredBillingSummary,
  getUpstreamRequestIdSourceLabel,
  renderAuditContent,
} from './format.ts'

const translate = ((
  key: string,
  options: Record<string, unknown> = {}
): string =>
  key.replaceAll(/{{(\w+)}}/g, (placeholder, name: string) =>
    Object.hasOwn(options, name)
      ? String(options[name])
      : placeholder
  )) as unknown as TFunction

describe('getUpstreamRequestIdSourceLabel', () => {
  test('maps known sources and legacy missing values', () => {
    const cases = [
      {
        source: 'X-Oneapi-Request-Id',
        expected: 'Upstream gateway own request ID (X-Oneapi-Request-Id)',
      },
      {
        source: 'X-Request-Id',
        expected:
          'Generic request ID (X-Request-Id), origin unknown, may be forwarded by a deeper proxy',
      },
      {
        source: 'x-future-request-id',
        expected: 'x-future-request-id',
      },
      {
        source: undefined,
        expected: 'Unknown (recorded before source tracking)',
      },
    ]

    for (const testCase of cases) {
      assert.equal(
        getUpstreamRequestIdSourceLabel(translate, testCase.source),
        testCase.expected
      )
    }
  })
})

describe('getTieredBillingSummary', () => {
  test('decodes production tiered billing logs and resolves the matched tier', () => {
    const summary = getTieredBillingSummary({
      billing_mode: 'tiered_expr',
      expr_b64:
        'dGllcigiYmFzZSIsIHAgKiAwLjggKyBjICogMi44ICsgY3IgKiAwLjIzKQ==',
      matched_tier: 'base',
    })

    assert.equal(summary?.tier.label, 'base')
    assert.deepEqual(
      summary?.priceEntries.map((entry) => [entry.field, entry.price]),
      [
        ['inputPrice', 0.8],
        ['outputPrice', 2.8],
      ]
    )
  })

  test('accepts URL-safe unpadded expression encoding', () => {
    const summary = getTieredBillingSummary({
      billing_mode: 'tiered_expr',
      billing_expr: 'tier("base", p * 1 + c * 2)',
      expr_b64: 'dGllcigiYmFzZSIsIHAgKiAxICsgYyAqIDIp',
      matched_tier: 'base',
    })

    assert.equal(summary?.tier.label, 'base')
  })
})

describe('renderAuditContent quota actions', () => {
  test('formats numeric add and subtract quotas with the log quota formatter', () => {
    const quota = 5_000_000
    const formattedQuota = formatLogQuota(quota)

    assert.equal(
      renderAuditContent(
        { op: { action: 'user.quota_add', params: { quota } } },
        translate
      ),
      `Administrator increased account quota by ${formattedQuota}`
    )
    assert.equal(
      renderAuditContent(
        { op: { action: 'user.quota_subtract', params: { quota } } },
        translate
      ),
      `Administrator decreased account quota by ${formattedQuota}`
    )
  })

  test('formats numeric override endpoints with the log quota formatter', () => {
    const from = 500_000
    const to = 5_000_000

    assert.equal(
      renderAuditContent(
        { op: { action: 'user.quota_override', params: { from, to } } },
        translate
      ),
      `Administrator changed account quota from ${formatLogQuota(from)} to ${formatLogQuota(to)}`
    )
  })

  test('preserves historical string quota parameters verbatim', () => {
    const quota = '¥10.000000 额度'
    const from = '$1.250000 quota'
    const to = '10 credits'

    assert.equal(
      renderAuditContent(
        { op: { action: 'user.quota_add', params: { quota } } },
        translate
      ),
      `Administrator increased account quota by ${quota}`
    )
    assert.equal(
      renderAuditContent(
        { op: { action: 'user.quota_subtract', params: { quota } } },
        translate
      ),
      `Administrator decreased account quota by ${quota}`
    )
    assert.equal(
      renderAuditContent(
        { op: { action: 'user.quota_override', params: { from, to } } },
        translate
      ),
      `Administrator changed account quota from ${from} to ${to}`
    )
  })

  test('keeps unknown actions and missing parameters on their existing fallbacks', () => {
    assert.equal(
      renderAuditContent(
        { op: { action: 'user.quota_unknown', params: { quota: 5_000_000 } } },
        translate
      ),
      null
    )
    assert.equal(
      renderAuditContent(
        { op: { action: 'user.quota_add', params: {} } },
        translate
      ),
      'Administrator increased account quota by {{quota}}'
    )
  })
})

describe('renderAuditContent relay suspension actions', () => {
  test('formats the relay suspension expiry timestamp for administrators', () => {
    const expiresAt = 1_800_000_000

    assert.equal(
      renderAuditContent(
        {
          op: {
            action: 'user.relay_block',
            params: { target_user_id: 42, expires_at: expiresAt },
          },
        },
        translate
      ),
      `Suspended relay access for user 42 until ${new Date(
        expiresAt * 1000
      ).toLocaleString()}`
    )
  })

  test('preserves an invalid historical expiry value', () => {
    const expiresAt = 'not-a-timestamp'

    assert.equal(
      renderAuditContent(
        {
          op: {
            action: 'user.relay_block',
            params: { target_user_id: 42, expires_at: expiresAt },
          },
        },
        translate
      ),
      `Suspended relay access for user 42 until ${expiresAt}`
    )
  })
})
