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
import { renderQuota } from '../../helpers/render';
import React, { useMemo, useState } from 'react';
import {
  Button,
  Card,
  Descriptions,
  Modal,
  Empty,
  Space,
  Tag,
  Typography,
} from '@douyinfe/semi-ui';
import CardTable from '../common/ui/CardTable';
import { InvoiceTaxPayment } from './InvoiceTax';
import { InvoiceCorrectionPanel } from './FinanceWorkflow';
import { InvoiceAmountFormula } from './InvoiceAmountFormula';
import { timestamp2string } from '../../helpers';
import { getInvoiceStatusColor, getInvoiceStatusText } from './ticketUtils';

const { Title, Text } = Typography;

const InvoiceDetail = ({
  invoice,
  orders = [],
  onStatusChange,
  loading = false,
  readonly = false,
  fallbackRemark = '',
  t,
}) => {
  const net = invoice?.invoice_net_cents ?? NaN;
  const tax = invoice?.invoice_tax_cents ?? NaN;
  const total =
    Number.isSafeInteger(net) &&
    Number.isSafeInteger(tax) &&
    net >= 0 &&
    tax >= 0
      ? net + tax
      : NaN;
  const [rejectInvoiceId, setRejectInvoiceId] = useState(null);
  const descriptionRows = useMemo(() => {
    if (!invoice) {
      return [];
    }
    return [
      { key: t('公司名称'), value: invoice.company_name || '-' },
      { key: t('税号'), value: invoice.tax_number || '-' },
      { key: t('接收邮箱'), value: invoice.email || '-' },
      { key: t('开户行'), value: invoice.bank_name || '-' },
      { key: t('银行账号'), value: invoice.bank_account || '-' },
      { key: t('注册地址'), value: invoice.company_address || '-' },
      { key: t('联系电话'), value: invoice.company_phone || '-' },
      {
        key: t('备注'),
        value: (
          <Text style={{ whiteSpace: 'pre-wrap' }}>
            {invoice.remark?.trim() || fallbackRemark.trim() || '-'}
          </Text>
        ),
      },
      {
        key: t('发票状态'),
        value: (
          <Tag
            color={getInvoiceStatusColor(invoice.invoice_status)}
            shape='circle'
          >
            {getInvoiceStatusText(invoice.invoice_status, t)}
          </Tag>
        ),
      },
      {
        key: t('申请金额'),
        value: Number(invoice.total_money || 0).toFixed(2),
      },
      {
        key: t('开具时间'),
        value: invoice.issued_time
          ? timestamp2string(invoice.issued_time)
          : '-',
      },
    ];
  }, [fallbackRemark, invoice, t]);

  const orderColumns = useMemo(
    () => [
      {
        title: t('订单号'),
        dataIndex: 'trade_no',
        key: 'trade_no',
        render: (value, order) => order.invoice_bonus ? (
          <div>
            {value}
            <div>{t('Bonus credit (not invoiced)')}: {renderQuota(order.invoice_bonus.quota)}</div>
            <div>{t('Linked top-up order')}: {order.invoice_bonus.parent_trade_no || '—'}</div>
          </div>
        ) : value,
      },
      {
        title: t('创建时间'),
        dataIndex: 'create_time',
        key: 'create_time',
        width: 180,
        render: (value) => (value ? timestamp2string(value) : '-'),
      },
      {
        title: t('Invoice amount'),
        dataIndex: 'money',
        key: 'money',
        width: 120,
        render: (value, order) =>
          order.invoice_amount_unverified
            ? t('Amount unverified')
            : Number(value || 0).toFixed(2),
      },
      {
        title: t('Order top-up amount'),
        dataIndex: 'original_recharge_money',
        key: 'original_recharge_money',
        width: 140,
        render: (value) => (value == null ? '—' : Number(value).toFixed(2)),
      },
      {
        title: t('完成时间'),
        dataIndex: 'complete_time',
        key: 'complete_time',
        width: 180,
        render: (value) => (value ? timestamp2string(value) : '-'),
      },
    ],
    [t],
  );

  return (
    <Card className='!rounded-2xl shadow-sm border-0'>
      <div className='flex flex-col gap-4'>
        <div className='flex items-center justify-between gap-3'>
          <div>
            <Title heading={5} className='!mb-1'>
              {t('发票信息')}
            </Title>
            <Text type='secondary'>{t('管理员可在此查看并处理发票申请')}</Text>
          </div>
          {!readonly && invoice && typeof onStatusChange === 'function' && (
            <Space>
              <Button
                theme='light'
                type='danger'
                disabled={loading}
                onClick={() => setRejectInvoiceId(invoice.id)}
              >
                {t('驳回申请')}
              </Button>
              <Modal
                centered
                visible={rejectInvoiceId === invoice.id}
                title={t('驳回申请')}
                okText={t('确认驳回')}
                cancelText={t('取消')}
                okButtonProps={{
                  type: 'danger',
                  theme: 'solid',
                  disabled: loading,
                }}
                autoFocus={false}
                onCancel={() => setRejectInvoiceId(null)}
                onOk={() => {
                  if (loading || rejectInvoiceId !== invoice.id) return;
                  setRejectInvoiceId(null);
                  onStatusChange(3);
                }}
              >
                <p>{t('确认操作')}</p>
                <p className='mt-2 break-words'>{invoice.company_name}</p>
              </Modal>
              <Button
                theme='solid'
                type='primary'
                loading={loading}
                disabled={
                  !!invoice.tax_charge && invoice.tax_charge.status !== 'paid'
                }
                onClick={() => onStatusChange(2)}
              >
                {t('标记已开具')}
              </Button>
            </Space>
          )}
        </div>

        {invoice ? (
          <>
            <Descriptions data={descriptionRows} />
            {invoice.invoice_type && !invoice.tax_charge && (
              <dl className='grid grid-cols-2 gap-2'>
                <dt>{t('Invoice type')}</dt>
                <dd>
                  {t(
                    invoice.invoice_type === 'special'
                      ? 'Special VAT invoice'
                      : 'Ordinary VAT invoice',
                  )}
                </dd>
                <dd className='col-span-2 min-w-0'>
                  <InvoiceAmountFormula
                    net={net}
                    tax={tax}
                    total={total}
                    totalLabel='invoice.amount.paid'
                  />
                </dd>
              </dl>
            )}
            {invoice.tax_charge && (
              <InvoiceTaxPayment
                charge={invoice.tax_charge}
                rejected={invoice.invoice_status === 3}
              />
            )}
            <div className='flex flex-col gap-2'>
              <Text strong>{t('关联订单')}</Text>
              <CardTable
                rowKey='id'
                columns={orderColumns}
                dataSource={orders}
                loading={loading}
                hidePagination
                empty={
                  <Empty
                    image={Empty.PRESENTED_IMAGE_SIMPLE}
                    description={t('暂无关联订单')}
                  />
                }
              />
            </div>
          </>
        ) : (
          <Empty
            image={Empty.PRESENTED_IMAGE_SIMPLE}
            description={t('暂无发票信息')}
          />
        )}
        {!readonly && invoice?.invoice_status === 2 && <InvoiceCorrectionPanel ticketId={invoice.ticket_id} />}
      </div>
    </Card>
  );
};

export default InvoiceDetail;
