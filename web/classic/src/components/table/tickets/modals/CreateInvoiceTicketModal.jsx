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
import React, { useContext, useEffect, useMemo, useRef, useState } from 'react';
import {
  Banner,
  Button,
  Checkbox,
  Col,
  Empty,
  Form,
  Input,
  Modal,
  Row,
  Space,
  Table,
  Typography,
} from '@douyinfe/semi-ui';
import {
  API,
  showError,
  showSuccess,
  timestamp2string,
} from '../../../../helpers';
import { StatusContext } from '../../../../context/Status';
import { InvoiceTaxFields } from '../../../ticket/InvoiceTax';
import { useNavigate } from 'react-router-dom';
import { invoiceInputCents } from '../../../../../../shared/finance-money';
import { filterInvoiceOrders } from '../../../../../../shared/invoice-order-filter';

const { Text, Title } = Typography;

const CreateInvoiceTicketModal = ({
  visible,
  onClose,
  onSuccess,
  onBack,
  t,
}) => {
  const [loading, setLoading] = useState(false);
  const navigate = useNavigate();
  const [tax, setTax] = useState({ ready: false, invoice_type: 'ordinary' });
  const [ordersLoading, setOrdersLoading] = useState(false);
  const [orders, setOrders] = useState([]);
  const [orderSearch, setOrderSearch] = useState('');
  const [appliedSearch, setAppliedSearch] = useState('');
  useEffect(() => {
    const timer = setTimeout(() => {
      setAppliedSearch(orderSearch);
    }, 300);
    return () => clearTimeout(timer);
  }, [orderSearch]);
  const filteredOrders = useMemo(
    () => filterInvoiceOrders(orders, appliedSearch),
    [orders, appliedSearch],
  );
  const [selectedOrderIds, setSelectedOrderIds] = useState([]);
  const [byAmount, setByAmount] = useState(true);
  const [available, setAvailable] = useState(null);
  const [amountText, setAmountText] = useState('');
  const cents = invoiceInputCents(amountText);
  const validAmount = cents > 0 && cents <= available && !ordersLoading;
  const invoiceAmount = byAmount
    ? cents / 100
    : Number(
        orders
          .filter((o) => selectedOrderIds.includes(o.id))
          .reduce((sum, o) => sum + Number(o.money || 0), 0)
          .toFixed(2),
      );
  const [refundConflict, setRefundConflict] = useState(null);
  const [refundConflictAcked, setRefundConflictAcked] = useState(false);
  const [statusState] = useContext(StatusContext);
  const minInvoiceAmount = Number(statusState?.status?.min_invoice_amount) || 0;
  const formApiRef = useRef(null);

  const loadOrders = async (signal) => {
    setOrdersLoading(true);
    try {
      const res = await API.get('/api/ticket/invoice/eligible_orders', {
        params: { invoice_type: tax.invoice_type, by_amount: byAmount },
        signal,
      });
      if (signal?.aborted) return;
      if (res.data?.success) {
        if (byAmount) setAvailable(res.data.data?.available_cents ?? null);
        else setOrders(res.data?.data || []);
      } else {
        showError(res.data?.message || t('加载订单失败'));
      }
    } catch (error) {
      if (signal?.aborted) return;
      showError(t('请求失败'));
    } finally {
      if (!signal?.aborted) setOrdersLoading(false);
    }
  };

  useEffect(() => {
    if (!visible) {
      setOrderSearch('');
      setAppliedSearch('');
      setSelectedOrderIds([]);
      setOrders([]);
      setByAmount(true);
      setAvailable(null);
      setAmountText('');
      formApiRef.current?.setValues({
        company_name: '',
        tax_number: '',
        invoice_content: '*生产生活服务*技术服务费',
        content: '',
      });
      return;
    }
    setSelectedOrderIds([]);
    setOrders([]);
    setAvailable(null);
    setAmountText('');
    const controller = new AbortController();
    loadOrders(controller.signal);
    return () => controller.abort();
  }, [visible, tax.invoice_type, byAmount]);

  useEffect(() => {
    if (visible) {
      API.get('/api/ticket/invoice/refund-check').then((res) => {
        if (res.data?.success) setRefundConflict(res.data.data);
      });
    } else {
      setRefundConflict(null);
      setRefundConflictAcked(false);
    }
  }, [visible]);

  const orderColumns = useMemo(
    () => [
      {
        title: t('交易号'),
        dataIndex: 'trade_no',
        key: 'trade_no',
        ellipsis: true,
      },
      {
        title: t('支付方式'),
        dataIndex: 'payment_method',
        key: 'payment_method',
        width: 100,
        render: (v) => v || '-',
      },
      {
        title: t('Remaining invoice amount'),
        dataIndex: 'money',
        key: 'money',
        width: 150,
        render: (v) => `¥ ${Number(v || 0).toFixed(2)}`,
      },
      {
        title: t('创建时间'),
        dataIndex: 'create_time',
        key: 'create_time',
        width: 160,
        render: (v) => (v ? timestamp2string(v) : '-'),
      },
    ],
    [t],
  );

  const rowSelection = useMemo(
    () => ({
      selectedRowKeys: selectedOrderIds,
      onChange: (keys) =>
        setSelectedOrderIds((previous) => {
          const visibleIds = new Set(filteredOrders.map((order) => order.id));
          return [
            ...new Set([
              ...previous.filter((id) => !visibleIds.has(id)),
              ...(keys || []).map(Number),
            ]),
          ];
        }),
    }),
    [selectedOrderIds, filteredOrders],
  );

  const canSubmit =
    tax.ready &&
    (byAmount ? validAmount : selectedOrderIds.length > 0) &&
    (minInvoiceAmount <= 0 || invoiceAmount >= minInvoiceAmount) &&
    !(refundConflict?.has_refunds && !refundConflictAcked);

  const handleSubmit = async (values) => {
    if (!tax.ready) return;
    if (byAmount && !validAmount) return;
    if (!byAmount && !selectedOrderIds.length) {
      showError(t('请选择至少一个充值订单'));
      return;
    }
    if (minInvoiceAmount > 0 && invoiceAmount < minInvoiceAmount) {
      showError(
        t('最低开票金额为 {{amount}} 元', { amount: minInvoiceAmount }),
      );
      return;
    }

    setLoading(true);
    try {
      const res = await API.post('/api/ticket/invoice/', {
        invoice_type: tax.invoice_type,
        tax_payment_method: tax.tax_payment_method,
        tax_quote: tax.tax_quote,
        subject: t('发票申请'),
        company_name: values.company_name,
        tax_number: values.tax_number,
        content: values.content || '',
        email: values.email || '',
        topup_order_ids: byAmount ? [] : selectedOrderIds,
        amount_cents: byAmount ? cents : undefined,
        refund_conflict_acknowledged: refundConflictAcked,
      });
      if (res.data?.success) {
        showSuccess(t('发票申请已提交'));
        onSuccess?.(res.data?.data);
        onClose?.();
        if (res.data.data?.invoice?.tax_charge?.status === 'pending')
          navigate(`/console/ticket/${res.data.data.ticket.id}`);
      } else {
        showError(res.data?.message || t('发票申请提交失败'));
        if (byAmount) {
          setAvailable(null);
          loadOrders();
        }
      }
    } catch (error) {
      showError(t('请求失败'));
    } finally {
      setLoading(false);
    }
  };

  return (
    <Modal
      title={t('申请开票')}
      visible={visible}
      onCancel={onClose}
      maskClosable={false}
      width='min(860px, calc(100vw - 32px))'
      centered
      bodyStyle={{
        overflowX: 'hidden',
        overflowY: 'auto',
        maxHeight: 'calc(90vh - 120px)',
      }}
      footer={
        <div className='flex items-center justify-between'>
          <div>
            {minInvoiceAmount > 0 && invoiceAmount < minInvoiceAmount && (
              <Text type='danger' size='small'>
                {t('最低开票金额为 {{amount}} 元，当前已选金额不足', {
                  amount: minInvoiceAmount,
                })}
              </Text>
            )}
          </div>
          <Space>
            <Button disabled={loading} onClick={onBack || onClose}>
              {onBack ? t('Back') : t('取消')}
            </Button>
            <Button
              theme='solid'
              type='primary'
              loading={loading}
              disabled={!canSubmit}
              onClick={() => formApiRef.current?.submitForm()}
            >
              {t('提交申请')}
            </Button>
          </Space>
        </div>
      }
    >
      <div className='flex flex-col gap-4'>
        <InvoiceTaxFields
          byAmount={byAmount}
          legacyTotalCents={Math.round(invoiceAmount * 100)}
          ids={selectedOrderIds}
          open={visible}
          onChange={setTax}
          type={tax.invoice_type}
          onTypeChange={(invoice_type) => {
            setSelectedOrderIds([]);
            setTax((current) => ({ ...current, invoice_type, ready: false }));
          }}
        />
        {refundConflict?.has_refunds && (
          <Banner
            type='warning'
            description={t(
              '您存在待处理的退款申请。如退款通过，当前申请的发票可能需要红冲处理。',
            )}
            closeIcon={null}
            style={{ marginBottom: 0 }}
          />
        )}
        {refundConflict?.has_refunds && (
          <Checkbox
            checked={refundConflictAcked}
            onChange={(e) => setRefundConflictAcked(e.target.checked)}
          >
            {t('我已了解并确认继续申请开票')}
          </Checkbox>
        )}
        <Button
          onClick={() => {
            setSelectedOrderIds([]);
            setAvailable(null);
            setByAmount(!byAmount);
          }}
        >
          {byAmount ? t('选择充值账单') : t('Invoice by amount')}
        </Button>
        {byAmount ? (
          <div>
            <Title heading={6} className='!mb-3'>
              1. {t('开票金额')} (CNY)
            </Title>
            <Input
              aria-label={t('开票金额')}
              value={amountText}
              onChange={setAmountText}
              validateStatus={amountText && !validAmount ? 'error' : undefined}
            />
            <Button
              theme='borderless'
              loading={ordersLoading}
              disabled={available === null}
              onClick={() => setAmountText((available / 100).toFixed(2))}
            >
              {t('Available to invoice: ¥{{amount}}', {
                amount: available === null ? '—' : (available / 100).toFixed(2),
              })}
            </Button>
          </div>
        ) : (
          <div>
            <Title heading={6} className='!mb-3'>
              1. {t('选择充值账单')}
            </Title>
            <Input
              aria-label={t('Search order number or exact amount')}
              placeholder={t('Search order number or exact amount')}
              value={orderSearch}
              onChange={setOrderSearch}
              showClear
            />
            <p aria-live='polite' className='my-2 text-sm'>
              {t('Matching orders: {{count}}', {
                count: filteredOrders.length,
              })}
            </p>
            <Table
              key={`${tax.invoice_type}:${appliedSearch}`}
              rowKey='id'
              columns={orderColumns}
              dataSource={filteredOrders}
              loading={ordersLoading}
              rowSelection={rowSelection}
              pagination={{
                pageSize: 10,
                showSizeChanger: false,
              }}
              size='small'
              scroll={{ x: 600 }}
              empty={
                <Empty
                  image={Empty.PRESENTED_IMAGE_SIMPLE}
                  description={t('暂无可开票的充值订单')}
                />
              }
            />
            <div
              className='flex flex-wrap gap-2 items-center justify-between mt-3 px-3 py-2 rounded-lg'
              style={{ background: 'var(--semi-color-fill-0)' }}
            >
              <Text type='secondary'>
                {t('已选择')}: {selectedOrderIds.length}/{orders.length}{' '}
                {t('笔')}
              </Text>
              <Space align='center'>
                <Text type='secondary'>{t('开票金额')}:</Text>
                <Text strong>¥ {invoiceAmount.toFixed(2)}</Text>
              </Space>
            </div>
          </div>
        )}
        {/* 第二部分：填写发票抬头 */}
        <div>
          <Title heading={6} className='!mb-3'>
            2. {t('填写发票抬头')}
          </Title>
          <Form
            initValues={{
              company_name: '',
              tax_number: '',
              email: '',
              invoice_content: '*生产生活服务*技术服务费',
              content: '',
            }}
            getFormApi={(api) => {
              formApiRef.current = api;
            }}
            onSubmit={handleSubmit}
            labelPosition='top'
          >
            <Row gutter={16}>
              <Col span={12}>
                <Form.Input
                  field='company_name'
                  label={t('单位名称')}
                  placeholder={t('请输入单位全称')}
                  showClear
                  rules={[{ required: true, message: t('单位名称不能为空') }]}
                />
              </Col>
              <Col span={12}>
                <Form.Input
                  field='tax_number'
                  label={t('纳税人识别号')}
                  placeholder={t('请输入18位统一社会信用代码')}
                  showClear
                  rules={[
                    { required: true, message: t('纳税人识别号不能为空') },
                  ]}
                />
              </Col>
            </Row>
            <Row gutter={16}>
              <Col span={12}>
                <Form.Input
                  field='invoice_content'
                  label={t('发票内容')}
                  disabled
                />
              </Col>
              <Col span={12}>
                <Form.Input
                  field='email'
                  label={t('接收邮箱')}
                  placeholder={t('接收电子发票的邮箱')}
                  showClear
                />
              </Col>
            </Row>
            <Form.Input
              field='content'
              label={t('开票备注')}
              placeholder={t('请简要说明用途')}
              maxLength={100}
              showClear
            />
          </Form>
        </div>
      </div>
    </Modal>
  );
};

export default CreateInvoiceTicketModal;
