import { zodResolver } from '@hookform/resolvers/zod'
import { useForm } from 'react-hook-form'
import { useTranslation } from 'react-i18next'
import { z } from 'zod'

import { Button } from '@/components/ui/button'
import {
  Form,
  FormControl,
  FormField,
  FormItem,
  FormLabel,
  FormMessage,
} from '@/components/ui/form'
import { Input } from '@/components/ui/input'
import { Switch } from '@/components/ui/switch'
import { Textarea } from '@/components/ui/textarea'

import { parseDiscountRisk } from '../../../../../shared/discount-risk'
import { SettingsSection } from '../components/settings-section'
import { useUpdateOption } from '../hooks/use-update-option'

const schema = z.object({
  enabled: z.boolean(),
  first_discount_only: z.boolean(),
  ip_limit_enabled: z.boolean(),
  device_limit_enabled: z.boolean(),
  retention_days: z.number().int().min(1).max(365),
  user_attempts_per_minute: z.number().int().min(1).max(1000),
  ip_attempts_per_minute: z.number().int().min(1).max(10000),
  blocked_user_ids: z.string(),
  blocked_ips: z.string(),
})
type Values = z.infer<typeof schema>

export function DiscountRiskSettingsSection(props: { value: string }) {
  const { t } = useTranslation()
  const update = useUpdateOption()
  const initial = parseDiscountRisk(props.value)
  const form = useForm<Values>({
    resolver: zodResolver(schema),
    defaultValues: {
      ...initial,
      blocked_user_ids: initial.blocked_user_ids.join('\n'),
      blocked_ips: initial.blocked_ips.join('\n'),
    },
  })
  const toggles = [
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
  ] as const
  const numbers = [
    ['retention_days', t('IP and device restriction period (days)'), 365],
    [
      'user_attempts_per_minute',
      t('Discount attempts per user per minute'),
      1000,
    ],
    ['ip_attempts_per_minute', t('Discount attempts per IP per minute'), 10000],
  ] as const
  async function submit(values: Values) {
    const ids = values.blocked_user_ids
      .split(/[\s,]+/)
      .filter(Boolean)
      .map(Number)
    if (ids.some((id) => !Number.isSafeInteger(id) || id <= 0)) {
      form.setError('blocked_user_ids', { message: t('Invalid user ID') })
      return
    }
    try {
      const result = await update.mutateAsync({
        key: 'discount_code_setting.risk_control',
        value: JSON.stringify({
          ...values,
          blocked_user_ids: ids,
          blocked_ips: values.blocked_ips.split(/[\s,]+/).filter(Boolean),
        }),
      })
      if (result.success) form.reset(values)
    } catch {
      // The mutation displays the error; retain the edited policy for retry.
    }
  }
  return (
    <SettingsSection
      title={t('Discount abuse protection')}
      description={t(
        'Redis required. Restrictions apply across all discount codes; IP and device history starts when enabled.'
      )}
    >
      <Form {...form}>
        <form onSubmit={form.handleSubmit(submit)} className='space-y-6'>
          <fieldset disabled={update.isPending} className='space-y-4'>
            {toggles.map(([name, label]) => (
              <FormField
                key={name}
                control={form.control}
                name={name}
                render={({ field }) => (
                  <FormItem className='flex items-center justify-between gap-4'>
                    <FormLabel>{label}</FormLabel>
                    <FormControl>
                      <Switch
                        checked={field.value}
                        onCheckedChange={field.onChange}
                      />
                    </FormControl>
                  </FormItem>
                )}
              />
            ))}
            <div className='grid gap-4 md:grid-cols-3'>
              {numbers.map(([name, label, max]) => (
                <FormField
                  key={name}
                  control={form.control}
                  name={name}
                  render={({ field }) => (
                    <FormItem>
                      <FormLabel>{label}</FormLabel>
                      <FormControl>
                        <Input
                          type='number'
                          min={1}
                          max={max}
                          step={1}
                          {...field}
                          onChange={(event) =>
                            field.onChange(event.target.valueAsNumber)
                          }
                        />
                      </FormControl>
                      <FormMessage />
                    </FormItem>
                  )}
                />
              ))}
            </div>
            <FormField
              control={form.control}
              name='blocked_user_ids'
              render={({ field }) => (
                <FormItem>
                  <FormLabel>{t('Blocked user IDs (one per line)')}</FormLabel>
                  <FormControl>
                    <Textarea {...field} />
                  </FormControl>
                  <FormMessage />
                </FormItem>
              )}
            />
            <FormField
              control={form.control}
              name='blocked_ips'
              render={({ field }) => (
                <FormItem>
                  <FormLabel>
                    {t('Blocked IP addresses (one per line)')}
                  </FormLabel>
                  <FormControl>
                    <Textarea {...field} />
                  </FormControl>
                  <FormMessage />
                </FormItem>
              )}
            />
          </fieldset>
          <Button
            type='submit'
            disabled={!form.formState.isDirty || update.isPending}
          >
            {t('Save')}
          </Button>
        </form>
      </Form>
    </SettingsSection>
  )
}
