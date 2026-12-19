/*
Copyright (C) 2025 QuantumNous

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
import React, { useEffect, useState, useContext } from 'react';
import { StatusContext } from '../../context/Status';
import { useTranslation } from 'react-i18next';
import { RefreshCw } from 'lucide-react';
import {
  Banner,
  Button,
  Input,
  InputNumber,
  Select,
  Space,
  Switch,
  Table,
} from '@douyinfe/semi-ui';
import { API, showError, showSuccess } from '../../helpers';
import { InvoiceAmountFormula } from './InvoiceAmountFormula';
import InvoiceGroupClose from './InvoiceGroupClose';

const modes = [
  { value: 'vat', label: 'VAT added to net amount', formula: 'B × (1 + r)' },
  {
    value: 'compound',
    label: 'Markup followed by VAT',
    formula: 'B × (1 + r)²',
  },
  {
    value: 'gross_up',
    label: 'Gross-up by total invoice amount',
    formula: 'B ÷ (1 − r)',
  },
];

function useInvoiceTaxConfig(admin = false) {
  const [config, setConfig] = useState(null);
  const [savedConfig, setSavedConfig] = useState(null);
  useEffect(() => {
    let active = true;
    API.get(
      admin ? '/api/option/invoice-tax' : '/api/ticket/invoice/tax-config',
    )
      .then(({ data }) => {
        if (!data.success) throw new Error(data.message);
        if (active) {
          setConfig(data.data);
          setSavedConfig(data.data);
        }
      })
      .catch((error) => {
        if (active) showError(error.message);
      });
    return () => {
      active = false;
    };
  }, [admin]);
  return [config, setConfig, savedConfig, setSavedConfig];
}

export function InvoiceTaxNotice() {
  const { t } = useTranslation();
  const [config] = useInvoiceTaxConfig();
  if (config?.invoice_self_service_restricted) {
    return (
      <Banner
        type='warning'
        description={t(
          'Only existing invoice-eligible orders can be invoiced for this account.',
        )}
      />
    );
  }
  return config?.module_enabled && config?.enabled ? (
    <Banner
      type='warning'
      description={t(
        'Invoice eligibility and type are fixed at checkout. Tax is included in the payment amount.',
      )}
    />
  ) : null;
}

export function InvoiceTaxFields({
  byAmount,
  ids,
  open,
  onChange,
  type,
  onTypeChange,
  legacyTotalCents,
}) {
  const { t } = useTranslation();
  const [config] = useInvoiceTaxConfig();
  const [payment, setPayment] = useState('balance');
  const [quote, setQuote] = useState(null);
  const [failed, setFailed] = useState(false);
  const [refresh, setRefresh] = useState(0);
  useEffect(() => {
    if (!open) return;
    const refreshQuote = () => setRefresh((value) => value + 1);
    window.addEventListener('focus', refreshQuote);
    return () => window.removeEventListener('focus', refreshQuote);
  }, [open]);
  const key = JSON.stringify(ids);
  useEffect(() => {
    let active = true;
    setQuote(null);
    setFailed(false);
    const selected = JSON.parse(key);
    if (
      open &&
      config &&
      !config.invoice_ticket_creation_blocked &&
      (config.module_enabled || config.invoice_workflow_required) &&
      selected.length
    ) {
      API.post('/api/ticket/invoice/tax-quote', {
        topup_order_ids: selected,
        invoice_type: type,
      })
        .then(({ data }) => {
          if (!data.success) throw new Error(data.message);
          if (active)
            setQuote({ ...data.data, requestKey: key, requestType: type });
        })
        .catch(() => {
          if (active) setFailed(true);
        });
    }
    return () => {
      active = false;
    };
  }, [key, type, config, open, refresh]);
  const current =
    quote?.requestKey === key && quote?.requestType === type ? quote : null;
  const method = current?.can_balance ? payment : 'online';
  useEffect(() => {
    onChange({
      ready:
        !!config &&
        !config.invoice_ticket_creation_blocked &&
        ((!config.module_enabled && !config.invoice_workflow_required) ||
          byAmount ||
          !!current),
      invoice_type: type,
      tax_payment_method: method,
      tax_quote: current?.token || '',
    });
  }, [byAmount, config, current, type, method, onChange]);
  if (!config) return <p>{t('Loading...')}</p>;
  if (config.invoice_ticket_creation_blocked) {
    return (
      <p role='status'>
        {t(
          'New invoice tickets are unavailable for this account. Existing tickets can still be processed.',
        )}
      </p>
    );
  }
  if (!config.module_enabled && !config.invoice_workflow_required)
    return ids.length > 0 ? (
      <InvoiceAmountFormula
        net={legacyTotalCents}
        tax={0}
        total={legacyTotalCents}
      />
    ) : null;
  return (
    <div className='space-y-3 my-4'>
      <InvoiceTaxNotice />
      <div className='flex items-center gap-2'>
        <Select
          className='flex-1 min-w-0'
          aria-label={t('Invoice type')}
          value={type}
          onChange={onTypeChange}
          optionList={[
            { value: 'ordinary', label: t('Ordinary VAT invoice') },
            { value: 'special', label: t('Special VAT invoice') },
          ]}
        />
        <Button
          type='tertiary'
          theme='borderless'
          icon={<RefreshCw size={16} />}
          aria-label={t('刷新')}
          title={t('刷新')}
          disabled={!ids.length}
          onClick={() => setRefresh((value) => value + 1)}
        />
      </div>
      {failed && (
        <Banner
          type='danger'
          description={t(
            'Tax quote unavailable. Refresh the selected orders and try again.',
          )}
        />
      )}
      {current && (
        <>
          <dl className='grid grid-cols-2 gap-2'>
            {!current.prepaid_only && (
              <>
                <dt>{t('Tax calculation mode')}</dt>
                <dd>
                  {t(modes.find((mode) => mode.value === current.mode)?.label)}
                </dd>
                <dt>{t('Invoice fee rate (%)')}</dt>
                <dd>{current.rate_bps / 100}%</dd>
              </>
            )}
          </dl>
          <InvoiceAmountFormula
            net={current.base_cents + current.prepaid_net_cents}
            tax={current.prepaid_tax_cents}
            additional={current.fee_cents}
            total={current.total_cents}
            totalLabel={
              current.prepaid_only
                ? 'invoice.amount.paid'
                : 'invoice.amount.total'
            }
          />
          {current.fee_cents > 0 && (
            <>
              <Select
                className='w-full'
                aria-label={t('Payment Method')}
                value={method}
                onChange={setPayment}
                optionList={[
                  {
                    value: 'balance',
                    label: t('Pay from balance'),
                    disabled: !current.can_balance,
                  },
                  { value: 'online', label: t('Pay full tax charge online') },
                ]}
              />
              {!current.can_balance && (
                <p>
                  {t(
                    'Balance payment is unavailable or insufficient. Pay the full tax charge online; split payments are not supported.',
                  )}
                </p>
              )}
              <p>
                {t(
                  'Tax payments rejected with the invoice are refunded to your account balance. CNY 1 equals one balance unit.',
                )}
              </p>
            </>
          )}
        </>
      )}
    </div>
  );
}

export function InvoiceTaxPayment({ charge, rejected }) {
  const { t } = useTranslation();
  const user = JSON.parse(localStorage.getItem('user') || 'null');
  const owner = user?.id === charge.user_id;
  const [data, setData] = useState(null);
  const [loading, setLoading] = useState(false);
  useEffect(() => {
    if (!owner) return;
    let active = true;
    const load = () =>
      API.get(`/api/ticket/invoice/${charge.ticket_id}/tax`)
        .then(({ data }) => {
          if (active && data.success) setData(data.data);
        })
        .catch(() => {});
    load();
    const timer = setInterval(load, 10000);
    return () => {
      active = false;
      clearInterval(timer);
    };
  }, [charge.ticket_id, owner]);
  const current = data?.charge || charge;
  const pay = async (method) => {
    setLoading(true);
    try {
      const { data } = await API.post(
        `/api/ticket/invoice/${charge.ticket_id}/tax/pay`,
        {
          payment_method: method,
        },
      );
      if (!data.success) throw new Error(data.message);
      const form = document.createElement('form');
      form.method = 'POST';
      form.action = data.data.url;
      Object.entries(data.data.params).forEach(([key, value]) => {
        const input = document.createElement('input');
        input.type = 'hidden';
        input.name = key;
        input.value = String(value);
        form.appendChild(input);
      });
      document.body.appendChild(form);
      form.submit();
      form.remove();
    } catch (error) {
      showError(error.message);
    } finally {
      setLoading(false);
    }
  };
  const labels = {
    pending: t('Tax payment pending'),
    paid: t('Tax paid'),
    refunded: t('Tax refunded to balance'),
  };
  let equationKey = 'invoice.amount.total';
  if (current.status === 'paid') equationKey = 'invoice.amount.paid';
  if (current.status === 'pending') equationKey = 'invoice.amount.due';
  return (
    <div className='space-y-3 my-4'>
      <dl className='grid grid-cols-2 gap-2'>
        <dt>{t('Invoice type')}</dt>
        <dd>
          {t(
            current.invoice_type === 'special'
              ? 'Special VAT invoice'
              : 'Ordinary VAT invoice',
          )}
        </dd>
        <dt>{t('Tax calculation mode')}</dt>
        <dd>
          {t(
            modes.find((mode) => mode.value === current.mode)?.label ??
              current.mode,
          )}
        </dd>
        <dt>{t('Invoice fee rate (%)')}</dt>
        <dd>{current.rate_bps / 100}%</dd>
        <dt>{t('Status')}</dt>
        <dd>{labels[current.status]}</dd>
      </dl>
      <InvoiceAmountFormula
        net={current.base_cents}
        tax={current.fee_cents}
        total={current.total_cents}
        totalLabel={equationKey}
      />
      {owner && current.status === 'pending' && !rejected && (
        <Space wrap>
          {(data?.payment_methods || [])
            .filter(
              (method) =>
                !current.payment_method || current.payment_method === method,
            )
            .map((method) => (
              <Button
                key={method}
                loading={loading}
                onClick={() => pay(method)}
              >
                {t('Pay full tax charge online')} ·{' '}
                {t(method === 'alipay' ? 'Alipay' : 'WeChat Pay')}
              </Button>
            ))}
          {data && !data.payment_methods.length && (
            <p>
              {t(
                'Online tax payment is currently unavailable. Contact the administrator.',
              )}
            </p>
          )}
        </Space>
      )}
    </div>
  );
}

export function InvoiceTaxSettings() {
  const [statusState, statusDispatch] = useContext(StatusContext);
  const { t } = useTranslation();
  const [config, setConfig, savedConfig, setSavedConfig] =
    useInvoiceTaxConfig(true);
  const [groups, setGroups] = useState(null);
  useEffect(() => {
    let active = true;
    API.get('/api/group/')
      .then(({ data }) => {
        if (!data.success) throw new Error(data.message);
        if (active)
          setGroups(
            Array.isArray(data.data) ? data.data : Object.keys(data.data ?? {}),
          );
      })
      .catch((error) => {
        if (active) showError(error.message);
      });
    return () => {
      active = false;
    };
  }, []);
  const [saving, setSaving] = useState(false);
  const [overdraftAmount, setOverdraftAmount] = useState(null);
  if (!config) return <p>{t('Loading...')}</p>;
  const amount =
    overdraftAmount ??
    ((config.refund_overdraft_limit_cents ?? 0) / 100).toFixed(2);
  const amountParts = /^(0|[1-9]\d*)(?:\.(\d{1,2}))?$/.exec(amount);
  const overdraftCents = amountParts
    ? Number(amountParts[1]) * 100 +
      Number((amountParts[2] ?? '').padEnd(2, '0'))
    : -1;
  const validOverdraft =
    Number.isSafeInteger(overdraftCents) && overdraftCents >= 0;
  const legacyBefore = config.legacy_invoice_before ?? 0;
  const validCutoff =
    Number.isSafeInteger(legacyBefore) &&
    legacyBefore >= 0 &&
    legacyBefore <= Date.parse('9999-12-31T00:00:00+08:00') / 1000 &&
    (legacyBefore === 0 || (legacyBefore + 28800) % 86400 === 0);
  const valid =
    validOverdraft &&
    validCutoff &&
    (!config.reconciliation_review_enabled ||
      (Number.isInteger(config.reconciliation_review_count) &&
        config.reconciliation_review_count >= 1)) &&
    [config.ordinary_rate_bps, config.special_rate_bps].every(
      (rate) => Number.isInteger(rate) && rate >= 0 && rate < 10000,
    );
  const rows = modes.flatMap((mode) =>
    ['ordinary', 'special'].map((type) => {
      const rate = config[`${type}_rate_bps`] / 10000;
      const cents = Math.round(
        mode.value === 'gross_up'
          ? 1000000 / (1 - rate)
          : 1000000 * (1 + rate) ** (mode.value === 'compound' ? 2 : 1),
      );
      return {
        id: `${type}-${mode.value}`,
        mode: `${t(mode.label)}: ${mode.formula}`,
        type: t(
          type === 'ordinary' ? 'Ordinary VAT invoice' : 'Special VAT invoice',
        ),
        fee: valid ? ((cents - 1000000) / 100).toFixed(2) : '-',
        total: valid ? (cents / 100).toFixed(2) : '-',
      };
    }),
  );
  const save = async () => {
    if (!valid) return;
    setSaving(true);
    try {
      const { data } = await API.put('/api/option/invoice-tax', {
        ...config,
        refund_overdraft_limit_cents: overdraftCents,
      });
      if (!data.success) throw new Error(data.message);
      setConfig(data.data);
      setSavedConfig(data.data);
      setOverdraftAmount(null);
      statusDispatch({
        type: 'set',
        payload: {
          ...statusState.status,
          finance_module_enabled: config.module_enabled,
        },
      });
      showSuccess(t('Saved successfully'));
    } catch (error) {
      showError(error.message);
    } finally {
      setSaving(false);
    }
  };
  return (
    <section className='space-y-4'>
      <h3>{t('Invoice tax charges')}</h3>
      <div className='space-y-2'>
        <label htmlFor='invoice-restricted-groups'>
          {t('Groups restricted from new invoicing')}
        </label>
        <Select
          id='invoice-restricted-groups'
          multiple
          filter
          style={{ width: '100%' }}
          disabled={saving || groups === null}
          value={config.invoice_restricted_groups ?? []}
          optionList={[
            ...new Set([
              ...(groups ?? []),
              ...(config.invoice_restricted_groups ?? []),
            ]),
          ].map((value) => ({ value, label: value }))}
          onChange={(invoice_restricted_groups) =>
            setConfig({ ...config, invoice_restricted_groups })
          }
        />
        <p>
          {config.invoice_restricted_groups_block_tickets
            ? t(
                'All new invoice tickets are blocked, including eligible historical orders. Existing tickets and refunds are unaffected.',
              )
            : t(
                'Existing invoice-eligible orders remain available. Other tickets and refunds are unaffected.',
              )}
        </p>
      </div>
      <div className='flex items-center gap-2'>
        <Switch
          id='invoice-block-tickets'
          checked={!!config.invoice_restricted_groups_block_tickets}
          disabled={saving}
          onChange={(invoice_restricted_groups_block_tickets) =>
            setConfig({ ...config, invoice_restricted_groups_block_tickets })
          }
        />
        <label htmlFor='invoice-block-tickets'>
          {t('Block all new invoice tickets for selected groups')}
        </label>
      </div>
      <InvoiceGroupClose
        disabled={
          saving ||
          !config.invoice_restricted_groups_block_tickets ||
          !config.invoice_restricted_groups?.length ||
          config.invoice_restricted_groups_block_tickets !==
            savedConfig?.invoice_restricted_groups_block_tickets ||
          JSON.stringify(config.invoice_restricted_groups) !==
            JSON.stringify(savedConfig?.invoice_restricted_groups)
        }
      />
      <div className='space-y-2'>
        <label htmlFor='refund-overdraft-amount'>
          {t('Refund grace amount (CNY, 0 to disable)')}
        </label>
        <Input
          id='refund-overdraft-amount'
          inputMode='decimal'
          value={amount}
          disabled={saving}
          aria-invalid={!validOverdraft}
          aria-describedby={
            !validOverdraft ? 'refund-overdraft-error' : undefined
          }
          onChange={setOverdraftAmount}
        />
        {!validOverdraft && (
          <p id='refund-overdraft-error' role='alert'>
            {t('Enter a non-negative amount with at most two decimal places.')}
          </p>
        )}
      </div>
      <div className='space-y-2'>
        <div id='refund-gift-policy-label'>
          {t('Refund gift recovery policy')}
        </div>
        <Select
          aria-labelledby='refund-gift-policy-label'
          style={{ width: '100%' }}
          value={config.refund_gift_recovery_policy ?? 'prior_expiry'}
          onChange={(refund_gift_recovery_policy) =>
            setConfig({ ...config, refund_gift_recovery_policy })
          }
          optionList={[
            { value: 'prior_expiry', label: t('Expire earlier gifts') },
            {
              value: 'proportional',
              label: t('Recover gifts proportionally per order'),
            },
            { value: 'none', label: t('Do not recover gifts') },
          ]}
        />
        <div>{t('Only applies to unprocessed refunds.')}</div>
      </div>
      <Space>
        <Switch
          checked={!!config.refund_settlement_guard_enabled}
          onChange={(refund_settlement_guard_enabled) =>
            setConfig({ ...config, refund_settlement_guard_enabled })
          }
          aria-label={t('Pause API consumption while a refund is pending')}
        />
        <span>{t('Pause API consumption while a refund is pending')}</span>
      </Space>
      <Space>
        <Switch
          checked={!!config.module_enabled}
          onChange={(module_enabled) =>
            setConfig({ ...config, module_enabled })
          }
          aria-label={t('Enable finance module')}
        />
        <span>{t('Enable finance module')}</span>
      </Space>
      <Space>
        <Switch
          checked={config.enabled}
          onChange={(enabled) => setConfig({ ...config, enabled })}
          aria-label={t('Collect invoice tax charges')}
        />
        <span>{t('Collect invoice tax charges')}</span>
      </Space>
      <Space>
        <Switch
          checked={!!config.legacy_free_ordinary_enabled}
          onChange={(legacy_free_ordinary_enabled) =>
            setConfig({ ...config, legacy_free_ordinary_enabled })
          }
          aria-label={t('Free ordinary invoices for historical payments')}
        />
        <span>{t('Free ordinary invoices for historical payments')}</span>
      </Space>
      <div className='space-y-2'>
        <label htmlFor='invoice-legacy-before'>
          {t('Allow orders completed before this date to request invoices')}
        </label>
        <input
          id='invoice-legacy-before'
          type='date'
          min='1970-01-02'
          max='9999-12-31'
          className='block w-full rounded border border-[var(--semi-color-border)] bg-transparent p-2'
          value={
            validCutoff && legacyBefore > 0
              ? new Date((legacyBefore + 28800) * 1000)
                  .toISOString()
                  .slice(0, 10)
              : ''
          }
          onChange={(event) =>
            setConfig({
              ...config,
              legacy_invoice_before: event.target.value
                ? Date.parse(`${event.target.value}T00:00:00+08:00`) / 1000
                : 0,
            })
          }
        />
        <p className='text-sm text-[var(--semi-color-text-2)]'>
          {t(
            'The cutoff is 00:00 Beijing time, excluding that date. Leave blank to disable historical eligibility. When free ordinary invoices are enabled, qualifying payments incur no additional invoice fee and cannot use this rule for special invoices; otherwise existing eligibility and fee rules apply.',
          )}
        </p>
      </div>
      {['ordinary', 'special'].map((type) => (
        <div key={type}>
          <label>
            {t(
              type === 'ordinary'
                ? 'Ordinary invoice fee (%)'
                : 'Special invoice fee (%)',
            )}
          </label>
          <InputNumber
            min={0}
            max={99.99}
            step={0.01}
            value={config[`${type}_rate_bps`] / 100}
            onChange={(value) =>
              setConfig({
                ...config,
                [`${type}_rate_bps`]: Math.round(Number(value) * 100),
              })
            }
          />
        </div>
      ))}
      <Select
        className='w-full'
        aria-label={t('Tax calculation mode')}
        value={config.mode}
        onChange={(mode) => setConfig({ ...config, mode })}
        optionList={modes.map((mode) => ({
          value: mode.value,
          label: t(mode.label),
        }))}
      />
      <p>
        {t(
          'Example: net amount CNY 10,000. Rates below use the current draft settings.',
        )}
      </p>
      <Table
        rowKey='id'
        pagination={false}
        scroll={{ x: 700 }}
        dataSource={rows}
        columns={[
          { title: t('Tax calculation mode'), dataIndex: 'mode' },
          { title: t('Invoice type'), dataIndex: 'type' },
          { title: t('Additional payment (CNY)'), dataIndex: 'fee' },
          { title: t('Invoice total (CNY)'), dataIndex: 'total' },
        ]}
      />
      <Button disabled={!valid} loading={saving} onClick={save}>
        {t('Save')}
      </Button>
    </section>
  );
}
