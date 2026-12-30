import { useEffect, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { Textarea } from '@/components/ui/textarea'

import { blockUserRelay, getUserRelayBlock, unblockUserRelay } from '../../api'
import type { User } from '../../types'

function toLocalDateTime(timestamp: number): string {
  const date = new Date(timestamp * 1000)
  const offset = date.getTimezoneOffset() * 60000
  return new Date(date.getTime() - offset).toISOString().slice(0, 16)
}

function defaultExpiry(): string {
  return toLocalDateTime(Math.floor(Date.now() / 1000) + 24 * 60 * 60)
}

export function RelayBlockDialog({
  open,
  onOpenChange,
  user,
  onSuccess,
}: {
  open: boolean
  onOpenChange: (open: boolean) => void
  user: User | null
  onSuccess: () => void
}) {
  const { t } = useTranslation()
  const [expiresAt, setExpiresAt] = useState(defaultExpiry)
  const [reason, setReason] = useState('')
  const [currentExpiry, setCurrentExpiry] = useState<number | null>(null)
  const [loading, setLoading] = useState(false)

  useEffect(() => {
    if (!open || !user) return
    setExpiresAt(defaultExpiry())
    setReason('')
    setCurrentExpiry(null)
    void getUserRelayBlock(user.id)
      .then((result) =>
        setCurrentExpiry(
          result.success && result.data ? result.data.expires_at : null
        )
      )
      .catch(() => setCurrentExpiry(null))
  }, [open, user])

  const handleBlock = async () => {
    if (!user || !expiresAt || !reason.trim()) return
    const timestamp = Math.floor(new Date(expiresAt).getTime() / 1000)
    if (
      !Number.isFinite(timestamp) ||
      timestamp <= Math.floor(Date.now() / 1000)
    ) {
      toast.error(t('Please select a future time'))
      return
    }
    setLoading(true)
    try {
      const result = await blockUserRelay(user.id, {
        expires_at: timestamp,
        reason: reason.trim(),
      })
      if (result.success) {
        toast.success(t('Relay access suspended'))
        onSuccess()
        onOpenChange(false)
      } else {
        toast.error(result.message || t('Operation failed'))
      }
    } catch {
      toast.error(t('Operation failed'))
    } finally {
      setLoading(false)
    }
  }

  const handleUnblock = async () => {
    if (!user) return
    setLoading(true)
    try {
      const result = await unblockUserRelay(user.id)
      if (result.success) {
        toast.success(t('Relay access restored'))
        onSuccess()
        onOpenChange(false)
      } else {
        toast.error(result.message || t('Operation failed'))
      }
    } catch {
      toast.error(t('Operation failed'))
    } finally {
      setLoading(false)
    }
  }

  if (!user) return null

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className='w-[560px] max-w-[92vw] sm:max-w-lg'>
        <DialogHeader>
          <DialogTitle>{t('Manage relay access')}</DialogTitle>
        </DialogHeader>
        <div className='space-y-4'>
          <p className='text-muted-foreground text-sm'>
            {t('User')}: {user.username} (#{user.id})
          </p>
          {currentExpiry && (
            <p className='text-destructive text-sm'>
              {t('Relay access is suspended until')}{' '}
              {new Date(currentExpiry * 1000).toLocaleString()}
            </p>
          )}
          <div className='space-y-2'>
            <label className='text-sm font-medium'>{t('Suspend until')}</label>
            <Input
              type='datetime-local'
              value={expiresAt}
              onChange={(event) => setExpiresAt(event.target.value)}
              disabled={loading}
            />
          </div>
          <div className='space-y-2'>
            <label className='text-sm font-medium'>
              {t('Administrator-only reason')}
            </label>
            <Textarea
              value={reason}
              onChange={(event) => setReason(event.target.value)}
              placeholder={t('Enter the reason for suspending relay access')}
              maxLength={1000}
              disabled={loading}
            />
          </div>
        </div>
        <DialogFooter>
          {currentExpiry && (
            <Button
              variant='outline'
              onClick={() => void handleUnblock()}
              disabled={loading}
            >
              {t('Restore relay access')}
            </Button>
          )}
          <Button
            onClick={() => void handleBlock()}
            disabled={loading || !reason.trim()}
          >
            {t('Suspend relay access')}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
