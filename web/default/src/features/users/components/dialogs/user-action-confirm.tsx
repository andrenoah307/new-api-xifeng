import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { ConfirmDialog } from '@/components/confirm-dialog'

import { updateEnterpriseAttribute, updateRoutingBatch } from '../../api'
import type { User } from '../../types'

export function UserActionConfirm({
  action,
  targets,
  onClose,
  onSaved,
}: {
  action: 'mark' | 'unmark' | 'clear'
  targets: User[]
  onClose: () => void
  onSaved?: () => void
}) {
  const { t } = useTranslation()
  const client = useQueryClient()
  const titles = {
    mark: t('Mark as enterprise users'),
    unmark: t('Remove enterprise status'),
    clear: t('Clear personal routing rules'),
  }
  const mutation = useMutation({
    mutationFn: async () => {
      const ids = targets.map((u) => u.id)
      const result =
        action === 'clear'
          ? await updateRoutingBatch({ action, user_ids: ids })
          : await updateEnterpriseAttribute(action, ids)
      if (!result.success) {
        throw new Error(result.message || t('Operation failed'))
      }
    },
    onSuccess: () => {
      void client.invalidateQueries({ queryKey: ['users'] })
      toast.success(t('Saved successfully'))
      onSaved?.()
      onClose()
    },
    onError: () => toast.error(t('Operation failed')),
  })
  return (
    <ConfirmDialog
      open
      title={titles[action]}
      confirmText={t('Confirm')}
      destructive={action !== 'mark'}
      isLoading={mutation.isPending}
      onOpenChange={(open) => {
        if (!open && !mutation.isPending) onClose()
      }}
      handleConfirm={() => mutation.mutate()}
      desc={
        <div className='space-y-2'>
          <p className='max-h-48 overflow-y-auto break-words'>
            {targets.map((u) => `${u.username} (#${u.id})`).join(', ')}
          </p>
          {action === 'clear' && (
            <p>
              {t(
                'Personal rules take priority. Enterprise rules apply to unmatched requests.'
              )}
            </p>
          )}
        </div>
      }
    />
  )
}
