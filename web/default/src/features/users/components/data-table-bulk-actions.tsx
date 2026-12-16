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
import type { Table } from '@tanstack/react-table'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'

import { DataTableBulkActions as BulkActionsToolbar } from '@/components/data-table'
import { Button } from '@/components/ui/button'

import type { User } from '../types'
import { UserRoutingDialog } from './dialogs/user-routing-dialog'

interface DataTableBulkActionsProps {
  table: Table<User>
}

export function DataTableBulkActions({ table }: DataTableBulkActionsProps) {
  const { t } = useTranslation()
  const [targets, setTargets] = useState<User[]>([])
  return (
    <>
      <BulkActionsToolbar table={table} entityName='user'>
        <Button
          size='sm'
          variant='outline'
          onClick={() =>
            setTargets(
              table
                .getFilteredSelectedRowModel()
                .rows.map((row) => row.original)
            )
          }
        >
          {t('Batch routing')}
        </Button>
      </BulkActionsToolbar>
      {targets.length > 0 && (
        <UserRoutingDialog
          mode='batch'
          targets={targets}
          onOpenChange={(open) => {
            if (!open) setTargets([])
          }}
          onSaved={() => table.resetRowSelection()}
        />
      )}
    </>
  )
}
