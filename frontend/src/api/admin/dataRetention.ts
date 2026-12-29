import { apiClient } from '../client'

export interface DataRetentionSettings {
  retention_days: number
}

export async function getDataRetention(): Promise<DataRetentionSettings> {
  const { data } = await apiClient.get<DataRetentionSettings>('/admin/settings/data-retention')
  return data
}

export async function updateDataRetention(value: DataRetentionSettings): Promise<DataRetentionSettings> {
  const { data } = await apiClient.put<DataRetentionSettings>('/admin/settings/data-retention', value)
  return data
}
