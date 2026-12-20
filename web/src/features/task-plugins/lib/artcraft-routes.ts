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
import { api } from '@/lib/api'
import { createServerError } from '@/lib/server-error-message'

import type { ApiResponse } from '../types'

export type ArtcraftRouteMapping = {
  inference_path: string
  plugin_key: string
  route_path: string
  method: string
}

export type ArtcraftMappingRoute = {
  method: string
  path: string
}

export type ArtcraftMappingPlugin = {
  key: string
  name: string
  models: string[]
  routes: ArtcraftMappingRoute[]
}

export type ArtcraftRouteMappingsPayload = {
  mappings: ArtcraftRouteMapping[]
  plugins: ArtcraftMappingPlugin[]
}

export async function getArtcraftRouteMappings() {
  const response = await api.get<ApiResponse<ArtcraftRouteMappingsPayload>>(
    '/api/artcraft/route_mappings'
  )
  return requireSuccess(response.data)
}

export async function updateArtcraftRouteMappings(
  mappings: ArtcraftRouteMapping[]
) {
  const response = await api.put<ApiResponse<ArtcraftRouteMapping[]>>(
    '/api/artcraft/route_mappings',
    { mappings },
    { skipBusinessError: true, skipErrorHandler: true }
  )
  return requireSuccess(response.data)
}

function requireSuccess<T>(response: ApiResponse<T>): T {
  if (!response.success) {
    throw createServerError(response)
  }
  return response.data
}
