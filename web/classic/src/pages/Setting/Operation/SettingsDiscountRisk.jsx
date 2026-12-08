import React, { useState } from 'react';
import { Button, Form } from '@douyinfe/semi-ui';
import { useTranslation } from 'react-i18next';
import { API, showError, showSuccess } from '../../../helpers';
import { parseDiscountRisk } from '../../../../../shared/discount-risk';

export default function SettingsDiscountRisk(props) {
  const { t } = useTranslation();
  const [saving, setSaving] = useState(false);
  const initial = parseDiscountRisk(props.value);
  const switches = [
    ['enabled', t('Enable discount abuse protection')],
    [
      'first_discount_only',
      t('One promotional recharge per user across all codes'),
    ],
    ['ip_limit_enabled', t('Limit promotional recharges by IP')],
    [
      'device_limit_enabled',
      t('Limit promotional recharges by browser device'),
    ],
  ];
  const numbers = [
    ['retention_days', t('IP and device restriction period (days)'), 365],
    [
      'user_attempts_per_minute',
      t('Discount attempts per user per minute'),
      1000,
    ],
    ['ip_attempts_per_minute', t('Discount attempts per IP per minute'), 10000],
  ];
  async function submit(values) {
    const ids = (values.blocked_user_ids ?? '')
      .split(/[\s,]+/)
      .filter(Boolean)
      .map(Number);
    if (ids.some((id) => !Number.isSafeInteger(id) || id <= 0)) {
      showError(t('Invalid user ID'));
      return;
    }
    setSaving(true);
    try {
      const response = await API.put('/api/option/', {
        key: 'discount_code_setting.risk_control',
        value: JSON.stringify({
          ...values,
          blocked_user_ids: ids,
          blocked_ips: (values.blocked_ips ?? '')
            .split(/[\s,]+/)
            .filter(Boolean),
        }),
      });
      if (!response.data.success) {
        showError(response.data.message);
        return;
      }
      showSuccess(t('保存成功'));
      props.refresh();
    } catch {
      showError(t('保存失败，请重试'));
    } finally {
      setSaving(false);
    }
  }
  return (
    <Form
      onSubmit={submit}
      disabled={saving}
      initValues={{
        ...initial,
        blocked_user_ids: initial.blocked_user_ids.join('\n'),
        blocked_ips: initial.blocked_ips.join('\n'),
      }}
    >
      <Form.Section text={t('Discount abuse protection')}>
        <p>
          {t(
            'Redis required. Restrictions apply across all discount codes; IP and device history starts when enabled.',
          )}
        </p>
        {switches.map(([field, label]) => (
          <Form.Switch key={field} field={field} label={label} />
        ))}
        {numbers.map(([field, label, max]) => (
          <Form.InputNumber
            key={field}
            field={field}
            label={label}
            min={1}
            max={max}
            precision={0}
          />
        ))}
        <Form.TextArea
          field='blocked_user_ids'
          label={t('Blocked user IDs (one per line)')}
        />
        <Form.TextArea
          field='blocked_ips'
          label={t('Blocked IP addresses (one per line)')}
        />
        <Button htmlType='submit' loading={saving}>
          {t('保存折扣码设置')}
        </Button>
      </Form.Section>
    </Form>
  );
}
