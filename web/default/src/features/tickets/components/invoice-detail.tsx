import { useState } from 'react'
import { useTranslation } from 'react-i18next'

import { formatQuota } from '@/lib/format'
import { ConfirmDialog } from '@/components/confirm-dialog'
import { StatusBadge } from '@/components/status-badge'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card'
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table'
import { formatTimestampToDate } from '@/lib/format'

import type { TicketInvoice, TicketInvoiceOrder } from '../api'
import { INVOICE_STATUS_CONFIG } from '../constants'
import { InvoiceCorrectionPanel } from './finance-workflow'
import { InvoiceAmountFormula } from './invoice-amount-formula'
import { InvoiceTaxPayment } from './invoice-tax-payment'

interface InvoiceDetailProps {
  invoice: TicketInvoice
  orders: TicketInvoiceOrder[]
  readonly?: boolean
  loading?: boolean
  onStatusChange?: (status: number) => void
  fallbackRemark?: string
}

export function InvoiceDetail({
  invoice,
  orders,
  readonly,
  loading,
  onStatusChange,
  fallbackRemark,
}: InvoiceDetailProps) {
  const { t } = useTranslation()
  const [rejectInvoiceId, setRejectInvoiceId] = useState<number | null>(null)
  const statusCfg = INVOICE_STATUS_CONFIG[invoice.invoice_status]
  const remark = invoice.remark?.trim() || fallbackRemark?.trim() || ''
  const net = invoice.invoice_net_cents ?? Number.NaN
  const tax = invoice.invoice_tax_cents ?? Number.NaN
  const total =
    Number.isSafeInteger(net) &&
    Number.isSafeInteger(tax) &&
    net >= 0 &&
    tax >= 0
      ? net + tax
      : Number.NaN

  return (
    <Card>
      <CardHeader className='flex flex-row items-center justify-between'>
        <CardTitle className='text-base'>{t('Invoice Detail')}</CardTitle>
        {statusCfg && (
          <StatusBadge
            label={t(statusCfg.labelKey)}
            variant={statusCfg.variant}
            copyable={false}
          />
        )}
      </CardHeader>
      <CardContent className='space-y-4'>
        {invoice.invoice_type && !invoice.tax_charge && (
          <dl className='grid grid-cols-2 gap-2 text-sm'>
            <dt>{t('Invoice type')}</dt>
            <dd>
              {t(
                invoice.invoice_type === 'special'
                  ? 'Special VAT invoice'
                  : 'Ordinary VAT invoice'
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
        <dl className='grid grid-cols-1 gap-x-4 gap-y-2 text-sm sm:grid-cols-2'>
          <div>
            <dt className='text-muted-foreground'>{t('Company Name')}</dt>
            <dd className='font-medium'>{invoice.company_name}</dd>
          </div>
          <div>
            <dt className='text-muted-foreground'>{t('Tax Number')}</dt>
            <dd className='font-mono text-xs'>{invoice.tax_number}</dd>
          </div>
          <div>
            <dt className='text-muted-foreground'>{t('Receiving Email')}</dt>
            <dd>{invoice.email || '-'}</dd>
          </div>
          <div>
            <dt className='text-muted-foreground'>{t('Bank Name')}</dt>
            <dd>{invoice.bank_name || '-'}</dd>
          </div>
          <div>
            <dt className='text-muted-foreground'>{t('Bank Account')}</dt>
            <dd className='font-mono text-xs'>{invoice.bank_account || '-'}</dd>
          </div>
          <div>
            <dt className='text-muted-foreground'>{t('Company Address')}</dt>
            <dd>{invoice.company_address || '-'}</dd>
          </div>
          <div>
            <dt className='text-muted-foreground'>{t('Company Phone')}</dt>
            <dd>{invoice.company_phone || '-'}</dd>
          </div>
          <div className='sm:col-span-2'>
            <dt className='text-muted-foreground'>{t('Remark')}</dt>
            <dd className='break-words whitespace-pre-wrap'>{remark || '-'}</dd>
          </div>
          <div>
            <dt className='text-muted-foreground'>{t('Applied Amount')}</dt>
            <dd className='font-mono font-medium text-red-600 dark:text-red-400'>
              ¥{invoice.total_money.toFixed(2)}
            </dd>
          </div>
          {invoice.issued_time > 0 && (
            <div>
              <dt className='text-muted-foreground'>{t('Issued At')}</dt>
              <dd>{formatTimestampToDate(invoice.issued_time)}</dd>
            </div>
          )}
        </dl>

        <div>
          <h4 className='text-muted-foreground mb-2 text-xs font-medium uppercase'>
            {t('Related Orders')}
          </h4>
          {orders.length > 0 ? (
            <div className='rounded-md border'>
              <Table>
                <TableHeader>
                  <TableRow>
                    <TableHead>{t('Order Number')}</TableHead>
                    <TableHead>{t('Creation Time')}</TableHead>
                    <TableHead>{t('Invoice amount')}</TableHead>
                    <TableHead>{t('Order top-up amount')}</TableHead>
                    <TableHead>{t('Completion Time')}</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {orders.map((o) => (
                    <TableRow key={o.id}>
                      <TableCell className='font-mono text-xs'>
                        {o.trade_no}
                        {o.invoice_bonus && (
                          <div className='text-muted-foreground mt-1 font-sans'>
                            {t('Bonus credit (not invoiced)')}: {formatQuota(o.invoice_bonus.quota)}
                            <br />
                            {t('Linked top-up order')}: {o.invoice_bonus.parent_trade_no || '—'}
                          </div>
                        )}
                      </TableCell>
                      <TableCell className='text-muted-foreground text-xs'>
                        {formatTimestampToDate(o.create_time)}
                      </TableCell>
                      <TableCell className='font-mono text-xs'>
                        {o.invoice_amount_unverified
                          ? t('Amount unverified')
                          : `¥${o.money.toFixed(2)}`}
                      </TableCell>
                      <TableCell className='font-mono text-xs'>
                        {o.original_recharge_money == null
                          ? '—'
                          : `¥${o.original_recharge_money.toFixed(2)}`}
                      </TableCell>
                      <TableCell className='text-muted-foreground text-xs'>
                        {formatTimestampToDate(o.complete_time)}
                      </TableCell>
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
            </div>
          ) : (
            <p className='text-muted-foreground text-sm'>
              {t('No associated orders')}
            </p>
          )}
        </div>

        {!readonly && invoice.invoice_status === 1 && (
          <div className='flex gap-2 pt-2'>
            <Button
              size='sm'
              disabled={
                loading ||
                (!!invoice.tax_charge && invoice.tax_charge.status !== 'paid')
              }
              onClick={() => onStatusChange?.(2)}
            >
              {t('Mark as Issued')}
            </Button>
            <Button
              variant='destructive'
              size='sm'
              disabled={loading}
              onClick={() => setRejectInvoiceId(invoice.id)}
            >
              {t('Reject Application')}
            </Button>
            <ConfirmDialog
              open={rejectInvoiceId === invoice.id}
              onOpenChange={(open) => {
                if (!open) setRejectInvoiceId(null)
              }}
              title={t('Reject Application')}
              desc={
                <>
                  {t('Are you sure?')}
                  <p className='mt-2 break-words'>{invoice.company_name}</p>
                </>
              }
              confirmText={t('Reject Application')}
              destructive
              disabled={loading}
              handleConfirm={() => {
                if (loading || rejectInvoiceId !== invoice.id) return
                setRejectInvoiceId(null)
                onStatusChange?.(3)
              }}
            />
          </div>
        )}
        {!readonly && invoice.invoice_status === 2 && (
          <InvoiceCorrectionPanel ticketId={invoice.ticket_id} />
        )}
      </CardContent>
    </Card>
  )
}
