import adminAccessKeys from './adminAccessKeys'
import mcp from './mcp'
import landing from './landing'
import common from './common'
import dashboard from './dashboard'
import channelMonitorV2 from './channelMonitorV2'
import batchImage from './batchImage'
import admin from './admin'
import misc from './misc'
import imageStudio from './imageStudio'
import feedback from './feedback'
import customModelPlaza from './customModelPlaza'
import upstreamSuppliers from './upstreamSuppliers'

import welfare from './welfare'

export default {
  ...welfare,
  adminAccessKeys,
  mcp,
  ...landing,
  ...common,
  ...dashboard,
  ...channelMonitorV2,
  ...batchImage,
  admin,
  ...misc,
  ...imageStudio,
  feedback,
  customModelPlaza,
  upstreamSuppliers,
}
