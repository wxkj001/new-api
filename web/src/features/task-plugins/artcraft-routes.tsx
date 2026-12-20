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
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Plus, RotateCcw, Save, Trash2 } from 'lucide-react'
import { useEffect, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { handleServerError } from '@/lib/handle-server-error'

import {
  getArtcraftRouteMappings,
  updateArtcraftRouteMappings,
  type ArtcraftMappingPlugin,
  type ArtcraftRouteMapping,
} from './lib/artcraft-routes'

const EMPTY_MAPPING: ArtcraftRouteMapping = {
  inference_path: '',
  plugin_key: '',
  route_path: '',
  method: 'POST',
}

export function ArtcraftRoutesPanel() {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const [draft, setDraft] = useState<ArtcraftRouteMapping[]>([])
  const query = useQuery({
    queryKey: ['artcraft-route-mappings'],
    queryFn: getArtcraftRouteMappings,
  })
  useEffect(() => {
    if (query.data) setDraft(query.data.mappings)
  }, [query.data])

  const plugins = query.data?.plugins ?? []
  const saveMutation = useMutation({
    mutationFn: updateArtcraftRouteMappings,
    onSuccess: (mappings) => {
      setDraft(mappings)
      void queryClient.invalidateQueries({ queryKey: ['artcraft-route-mappings'] })
      toast.success(t('Artcraft route mappings saved'))
    },
    onError: (error) => handleServerError(error),
  })

  const updateRow = (index: number, patch: Partial<ArtcraftRouteMapping>) => {
    setDraft((rows) =>
      rows.map((row, i) => {
        if (i !== index) return row
        const next = { ...row, ...patch }
        if (patch.plugin_key !== undefined) {
          const routes = plugins
            .find((plugin) => plugin.key === patch.plugin_key)
            ?.routes.map((route) => route.path)
          if (routes?.length && !routes.includes(next.route_path)) {
            next.route_path = routes[0]
          }
        }
        return next
      })
    )
  }

  const routeOptions = (plugin?: ArtcraftMappingPlugin) =>
    plugin?.routes.map((route) => route.path) ?? []

  return (
    <div className='flex h-full min-h-0 flex-col gap-4'>
      <div className='space-y-1 text-sm text-muted-foreground'>
        <p>
          {t(
            'The Artcraft desktop client calls /v1/generate/* paths. Map each path to the task plugin route whose protocol that path uses; requests are then submitted for the model configured on this site by normal channel selection, billing and task plugins.'
          )}
        </p>
        <p>
          {t(
            'Use a trailing * to match a subtree. The last segment of the Artcraft path becomes the {model} parameter of the plugin route.'
          )}
        </p>
      </div>
      <div className='min-h-0 flex-1 overflow-auto rounded-md border'>
        <table className='w-full text-sm'>
          <thead className='bg-muted/50 text-left'>
            <tr>
              <th className='px-3 py-2 font-medium'>
                {t('Artcraft inference path')}
              </th>
              <th className='px-3 py-2 font-medium'>{t('Task plugin')}</th>
              <th className='px-3 py-2 font-medium'>{t('Plugin route')}</th>
              <th className='w-12 px-3 py-2' />
            </tr>
          </thead>
          <tbody>
            {draft.map((row, index) => {
              const plugin = plugins.find((p) => p.key === row.plugin_key)
              const routes = routeOptions(plugin)
              return (
                <tr key={index} className='border-t'>
                  <td className='px-3 py-2'>
                    <Input
                      value={row.inference_path}
                      placeholder='/v1/generate/video/*'
                      className='font-mono text-xs'
                      onChange={(event) =>
                        updateRow(index, {
                          inference_path: event.target.value,
                        })
                      }
                    />
                  </td>
                  <td className='px-3 py-2'>
                    <select
                      className='h-9 w-full rounded-md border bg-transparent px-2 text-sm'
                      value={row.plugin_key}
                      onChange={(event) =>
                        updateRow(index, { plugin_key: event.target.value })
                      }
                    >
                      <option value=''>{t('Select a plugin')}</option>
                      {plugins.map((option) => (
                        <option key={option.key} value={option.key}>
                          {option.name || option.key}
                        </option>
                      ))}
                    </select>
                  </td>
                  <td className='px-3 py-2'>
                    <select
                      className='h-9 w-full rounded-md border bg-transparent px-2 font-mono text-xs'
                      value={row.route_path}
                      onChange={(event) =>
                        updateRow(index, { route_path: event.target.value })
                      }
                    >
                      <option value=''>{t('Select a route')}</option>
                      {routes.map((path) => (
                        <option key={path} value={path}>
                          {path}
                        </option>
                      ))}
                    </select>
                  </td>
                  <td className='px-3 py-2 text-right'>
                    <Button
                      variant='ghost'
                      size='icon-sm'
                      aria-label={t('Remove mapping')}
                      onClick={() =>
                        setDraft((rows) => rows.filter((_, i) => i !== index))
                      }
                    >
                      <Trash2 />
                    </Button>
                  </td>
                </tr>
              )
            })}
          </tbody>
        </table>
        {draft.length === 0 && (
          <p className='p-6 text-center text-sm text-muted-foreground'>
            {t('No Artcraft route mappings yet.')}
          </p>
        )}
      </div>
      <div className='flex shrink-0 items-center justify-between gap-2'>
        <Button
          variant='outline'
          onClick={() => setDraft((rows) => [...rows, { ...EMPTY_MAPPING }])}
        >
          <Plus />
          {t('Add mapping')}
        </Button>
        <div className='flex items-center gap-2'>
          <Button
            variant='ghost'
            disabled={!query.data || saveMutation.isPending}
            onClick={() => setDraft(query.data?.mappings ?? [])}
          >
            <RotateCcw />
            {t('Reset')}
          </Button>
          <Button
            disabled={saveMutation.isPending || query.isLoading}
            onClick={() => saveMutation.mutate(draft)}
          >
            <Save />
            {t('Save')}
          </Button>
        </div>
      </div>
    </div>
  )
}
