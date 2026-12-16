// Infrastruktur hello-api-go untuk satu environment (dev/prod) dalam satu resource group.
// Dijalankan oleh pipeline: az deployment group create --template-file infra/main.bicep
targetScope = 'resourceGroup'

@description('Nama environment: dev atau prod')
@allowed(['dev', 'prod'])
param environmentName string = 'dev'

@description('Lokasi resource, default mengikuti resource group')
param location string = resourceGroup().location

@description('Nama aplikasi, dipakai sebagai prefix nama resource')
param appName string = 'hello-api-go'

@description('Image container yang dideploy. Default image quickstart Microsoft untuk deploy pertama sebelum image sendiri ada di ACR.')
param containerImage string = 'mcr.microsoft.com/k8se/quickstart:latest'

@description('Port yang didengarkan container')
param targetPort int = 3000

@description('Password admin PostgreSQL. Dari GitHub secret POSTGRES_ADMIN_PASSWORD; disimpan ke Key Vault, tidak pernah ke log.')
@secure()
@minLength(12)
param postgresAdminPassword string

@description('Nama login admin PostgreSQL')
param postgresAdminLogin string = 'pgadmin'

@description('Nama database aplikasi')
param postgresDatabaseName string = 'app'

@description('Region PostgreSQL. Boleh beda dari resource group bila SKU tidak tersedia di region utama (SkuNotAvailable).')
param postgresLocation string = location

@description('SKU PostgreSQL, cek dengan: az postgres flexible-server list-skus --location <region>')
param postgresSkuName string = 'Standard_B1ms'

@description('Tier SKU PostgreSQL: Burstable, GeneralPurpose, atau MemoryOptimized')
@allowed(['Burstable', 'GeneralPurpose', 'MemoryOptimized'])
param postgresSkuTier string = 'Burstable'

@description('Email penerima alert Azure Monitor dan publisher APIM. Kosong = alert tanpa email (hanya tercatat di portal).')
param alertEmail string = ''

var suffix = uniqueString(resourceGroup().id)
var tags = {
  app: appName
  environment: environmentName
  managedBy: 'bicep'
}

// Log Analytics: tujuan log container (stdout/stderr) dan metrik environment.
resource logAnalytics 'Microsoft.OperationalInsights/workspaces@2022-10-01' = {
  name: 'log-${appName}-${environmentName}'
  location: location
  tags: tags
  properties: {
    sku: {
      name: 'PerGB2018'
    }
    retentionInDays: 30
  }
}

// Azure Container Registry: tempat image dari pipeline. Admin user dimatikan,
// akses tarik image lewat managed identity (AcrPull), push lewat identitas GitHub.
resource acr 'Microsoft.ContainerRegistry/registries@2023-07-01' = {
  name: 'acr${replace(appName, '-', '')}${suffix}'
  location: location
  tags: tags
  sku: {
    name: 'Basic'
  }
  properties: {
    adminUserEnabled: false
  }
}

// Identitas container app untuk menarik image dari ACR tanpa password.
resource identity 'Microsoft.ManagedIdentity/userAssignedIdentities@2023-01-31' = {
  name: 'id-${appName}-${environmentName}'
  location: location
  tags: tags
}

var acrPullRoleId = subscriptionResourceId('Microsoft.Authorization/roleDefinitions', '7f951dda-4ed3-4680-a7ca-43fe172d538d')

resource acrPull 'Microsoft.Authorization/roleAssignments@2022-04-01' = {
  name: guid(acr.id, identity.id, acrPullRoleId)
  scope: acr
  properties: {
    principalId: identity.properties.principalId
    principalType: 'ServicePrincipal'
    roleDefinitionId: acrPullRoleId
  }
}

// PostgreSQL Flexible Server: tier Burstable B1ms (paling murah; masuk kuota
// gratis 12 bulan untuk akun baru). Akses publik hanya dari layanan Azure
// (firewall 0.0.0.0) agar Container Apps bisa terhubung tanpa VNet.
// Nama ikut hash region supaya pindah region (SkuNotAvailable) tidak bentrok
// dengan server lama yang gagal; lokasi resource tidak bisa diubah di tempat.
resource postgres 'Microsoft.DBforPostgreSQL/flexibleServers@2023-06-01-preview' = {
  name: 'pg-${appName}-${environmentName}-${take(uniqueString(resourceGroup().id, postgresLocation), 8)}'
  location: postgresLocation
  tags: tags
  sku: {
    name: postgresSkuName
    tier: postgresSkuTier
  }
  properties: {
    version: '16'
    administratorLogin: postgresAdminLogin
    administratorLoginPassword: postgresAdminPassword
    storage: {
      storageSizeGB: 32
    }
    backup: {
      backupRetentionDays: 7
      geoRedundantBackup: 'Disabled'
    }
    highAvailability: {
      mode: 'Disabled'
    }
    authConfig: {
      passwordAuth: 'Enabled'
      activeDirectoryAuth: 'Disabled'
    }
  }
}

resource postgresAllowAzure 'Microsoft.DBforPostgreSQL/flexibleServers/firewallRules@2023-06-01-preview' = {
  parent: postgres
  name: 'AllowAzureServices'
  properties: {
    startIpAddress: '0.0.0.0'
    endIpAddress: '0.0.0.0'
  }
}

resource postgresDb 'Microsoft.DBforPostgreSQL/flexibleServers/databases@2023-06-01-preview' = {
  parent: postgres
  name: postgresDatabaseName
  properties: {
    charset: 'UTF8'
    collation: 'en_US.utf8'
  }
}

// Key Vault (RBAC): menyimpan DATABASE_URL. Container app membacanya lewat
// managed identity (role Key Vault Secrets User), jadi connection string tidak
// pernah ditulis di env Bicep maupun di pipeline.
// Nama maksimal 24 karakter dan global unik.
resource keyVault 'Microsoft.KeyVault/vaults@2023-07-01' = {
  name: 'kv-${take(replace(appName, '-', ''), 10)}-${environmentName}-${take(suffix, 6)}'
  location: location
  tags: tags
  properties: {
    tenantId: subscription().tenantId
    sku: {
      family: 'A'
      name: 'standard'
    }
    enableRbacAuthorization: true
    enableSoftDelete: true
    softDeleteRetentionInDays: 7
  }
}

resource databaseUrlSecret 'Microsoft.KeyVault/vaults/secrets@2023-07-01' = {
  parent: keyVault
  name: 'database-url'
  properties: {
    value: 'postgres://${postgresAdminLogin}:${uriComponent(postgresAdminPassword)}@${postgres.properties.fullyQualifiedDomainName}:5432/${postgresDatabaseName}?sslmode=require'
  }
}

var keyVaultSecretsUserRoleId = subscriptionResourceId('Microsoft.Authorization/roleDefinitions', '4633458b-17de-408a-b874-0445c86b69e6')

resource keyVaultSecretsUser 'Microsoft.Authorization/roleAssignments@2022-04-01' = {
  name: guid(keyVault.id, identity.id, keyVaultSecretsUserRoleId)
  scope: keyVault
  properties: {
    principalId: identity.properties.principalId
    principalType: 'ServicePrincipal'
    roleDefinitionId: keyVaultSecretsUserRoleId
  }
}

// Container Apps environment: wadah bersama untuk satu atau lebih container app.
resource containerEnv 'Microsoft.App/managedEnvironments@2023-05-01' = {
  name: 'cae-${appName}-${environmentName}'
  location: location
  tags: tags
  properties: {
    appLogsConfiguration: {
      destination: 'log-analytics'
      logAnalyticsConfiguration: {
        customerId: logAnalytics.properties.customerId
        sharedKey: logAnalytics.listKeys().primarySharedKey
      }
    }
  }
}

// Container app: ingress publik HTTPS, probe ke /health, scale 0..1 untuk dev.
resource containerApp 'Microsoft.App/containerApps@2023-05-01' = {
  name: '${appName}-${environmentName}'
  location: location
  tags: tags
  identity: {
    type: 'UserAssigned'
    userAssignedIdentities: {
      '${identity.id}': {}
    }
  }
  properties: {
    managedEnvironmentId: containerEnv.id
    configuration: {
      ingress: {
        external: true
        targetPort: targetPort
        transport: 'auto'
        allowInsecure: false
      }
      registries: [
        {
          server: acr.properties.loginServer
          identity: identity.id
        }
      ]
      // Secret container app yang menunjuk ke Key Vault; nilainya ditarik oleh
      // platform memakai managed identity saat revisi dibuat.
      secrets: [
        {
          name: 'database-url'
          keyVaultUrl: databaseUrlSecret.properties.secretUri
          identity: identity.id
        }
      ]
    }
    template: {
      containers: [
        {
          name: appName
          image: containerImage
          resources: {
            cpu: json('0.25')
            memory: '0.5Gi'
          }
          env: [
            { name: 'APP_ENV', value: environmentName }
            { name: 'PORT', value: string(targetPort) }
            { name: 'DATABASE_URL', secretRef: 'database-url' }
          ]
          probes: [
            {
              type: 'Readiness'
              httpGet: {
                path: '/health'
                port: targetPort
              }
              initialDelaySeconds: 3
              periodSeconds: 10
            }
            {
              type: 'Liveness'
              httpGet: {
                path: '/health'
                port: targetPort
              }
              initialDelaySeconds: 10
              periodSeconds: 30
            }
          ]
        }
      ]
      scale: {
        minReplicas: environmentName == 'prod' ? 1 : 0
        maxReplicas: environmentName == 'prod' ? 3 : 1
        rules: [
          {
            name: 'http'
            http: {
              metadata: {
                concurrentRequests: '50'
              }
            }
          }
        ]
      }
    }
  }
  dependsOn: [
    acrPull
    keyVaultSecretsUser
    postgresAllowAzure
    postgresDb
  ]
}

// ---------------------------------------------------------------------------
// API Management (tier Consumption): gerbang di depan container app.
// Consumption dipilih karena pay-per-call (1 juta panggilan pertama per bulan
// gratis) dan terbentuk dalam hitungan menit, sehingga tetap layak dipakai
// setelah masa trial. Tier Developer ~USD 50/bulan dan 30-45 menit provisioning.
// ---------------------------------------------------------------------------
resource apim 'Microsoft.ApiManagement/service@2023-05-01-preview' = {
  name: 'apim-${appName}-${environmentName}-${take(suffix, 6)}'
  location: location
  tags: tags
  sku: {
    name: 'Consumption'
    capacity: 0
  }
  identity: {
    type: 'SystemAssigned'
  }
  properties: {
    publisherEmail: empty(alertEmail) ? 'noreply@example.com' : alertEmail
    publisherName: appName
  }
}

// API diimpor dari openapi.json yang sama dengan yang disajikan aplikasi di /openapi.json.
// Subscription key dikirim lewat header x-api-key (atau query api-key).
resource apimApi 'Microsoft.ApiManagement/service/apis@2023-05-01-preview' = {
  parent: apim
  name: appName
  properties: {
    displayName: appName
    path: ''
    protocols: ['https']
    format: 'openapi+json'
    value: loadTextContent('../openapi.json')
    serviceUrl: 'https://${containerApp.properties.configuration.ingress.fqdn}'
    subscriptionRequired: true
    subscriptionKeyParameterNames: {
      header: 'x-api-key'
      query: 'api-key'
    }
  }
}

resource apimApiPolicy 'Microsoft.ApiManagement/service/apis/policies@2023-05-01-preview' = {
  parent: apimApi
  name: 'policy'
  properties: {
    format: 'rawxml'
    value: loadTextContent('./apim-policy.xml')
  }
}

// Product: paket akses yang berisi API ini; subscription key dibuat per product.
resource apimProduct 'Microsoft.ApiManagement/service/products@2023-05-01-preview' = {
  parent: apim
  name: 'dev'
  properties: {
    displayName: 'dev'
    description: 'Akses development ke ${appName}'
    subscriptionRequired: true
    approvalRequired: false
    state: 'published'
  }
}

resource apimProductApi 'Microsoft.ApiManagement/service/products/apis@2023-05-01-preview' = {
  parent: apimProduct
  name: apimApi.name
}

// Satu subscription key untuk pipeline dan uji manual. Nilainya dibaca lewat
// listSecrets (tidak muncul di output deployment).
resource apimSubscription 'Microsoft.ApiManagement/service/subscriptions@2023-05-01-preview' = {
  parent: apim
  name: 'dev-key'
  properties: {
    scope: apimProduct.id
    displayName: 'dev-key'
    state: 'active'
  }
}

// ---------------------------------------------------------------------------
// Azure Monitor: action group (email) + tiga metric alert.
// Alert dibuat di sini supaya ikut hidup lagi saat environment dibangun ulang.
// ---------------------------------------------------------------------------
resource actionGroup 'Microsoft.Insights/actionGroups@2023-01-01' = {
  name: 'ag-${appName}-${environmentName}'
  location: 'global'
  tags: tags
  properties: {
    groupShortName: take('${environmentName}-alerts', 12)
    enabled: true
    emailReceivers: empty(alertEmail) ? [] : [
      {
        name: 'owner'
        emailAddress: alertEmail
        useCommonAlertSchema: true
      }
    ]
  }
}

// CPU container app > 80% dari 0.25 vCPU (UsageNanoCores dalam nano-core) selama 5 menit.
resource alertAppCpu 'Microsoft.Insights/metricAlerts@2018-03-01' = {
  name: 'alert-${appName}-${environmentName}-cpu'
  location: 'global'
  tags: tags
  properties: {
    description: 'CPU container app di atas 80% selama 5 menit'
    severity: 2
    enabled: true
    scopes: [containerApp.id]
    evaluationFrequency: 'PT1M'
    windowSize: 'PT5M'
    targetResourceType: 'Microsoft.App/containerApps'
    targetResourceRegion: location
    criteria: {
      'odata.type': 'Microsoft.Azure.Monitor.SingleResourceMultipleMetricCriteria'
      allOf: [
        {
          name: 'cpu'
          criterionType: 'StaticThresholdCriterion'
          metricNamespace: 'Microsoft.App/containerApps'
          metricName: 'UsageNanoCores'
          operator: 'GreaterThan'
          threshold: 200000000
          timeAggregation: 'Average'
        }
      ]
    }
    actions: [
      { actionGroupId: actionGroup.id }
    ]
  }
}

// Lebih dari 5 respons 5xx dalam 5 menit.
resource alertApp5xx 'Microsoft.Insights/metricAlerts@2018-03-01' = {
  name: 'alert-${appName}-${environmentName}-5xx'
  location: 'global'
  tags: tags
  properties: {
    description: 'Lebih dari 5 respons 5xx dalam 5 menit'
    severity: 1
    enabled: true
    scopes: [containerApp.id]
    evaluationFrequency: 'PT1M'
    windowSize: 'PT5M'
    targetResourceType: 'Microsoft.App/containerApps'
    targetResourceRegion: location
    criteria: {
      'odata.type': 'Microsoft.Azure.Monitor.SingleResourceMultipleMetricCriteria'
      allOf: [
        {
          name: 'http5xx'
          criterionType: 'StaticThresholdCriterion'
          metricNamespace: 'Microsoft.App/containerApps'
          metricName: 'Requests'
          operator: 'GreaterThan'
          threshold: 5
          timeAggregation: 'Total'
          dimensions: [
            {
              name: 'statusCodeCategory'
              operator: 'Include'
              values: ['5xx']
            }
          ]
        }
      ]
    }
    actions: [
      { actionGroupId: actionGroup.id }
    ]
  }
}

// CPU PostgreSQL > 80% selama 5 menit (padanan alert CPU node di Grafana).
resource alertPgCpu 'Microsoft.Insights/metricAlerts@2018-03-01' = {
  name: 'alert-${appName}-${environmentName}-pg-cpu'
  location: 'global'
  tags: tags
  properties: {
    description: 'CPU PostgreSQL di atas 80% selama 5 menit'
    severity: 2
    enabled: true
    scopes: [postgres.id]
    evaluationFrequency: 'PT1M'
    windowSize: 'PT5M'
    targetResourceType: 'Microsoft.DBforPostgreSQL/flexibleServers'
    targetResourceRegion: postgresLocation
    criteria: {
      'odata.type': 'Microsoft.Azure.Monitor.SingleResourceMultipleMetricCriteria'
      allOf: [
        {
          name: 'pgcpu'
          criterionType: 'StaticThresholdCriterion'
          metricNamespace: 'Microsoft.DBforPostgreSQL/flexibleServers'
          metricName: 'cpu_percent'
          operator: 'GreaterThan'
          threshold: 80
          timeAggregation: 'Average'
        }
      ]
    }
    actions: [
      { actionGroupId: actionGroup.id }
    ]
  }
}

output acrLoginServer string = acr.properties.loginServer
output acrName string = acr.name
output containerAppName string = containerApp.name
output appUrl string = 'https://${containerApp.properties.configuration.ingress.fqdn}'
output logAnalyticsWorkspaceId string = logAnalytics.id
output postgresHost string = postgres.properties.fullyQualifiedDomainName
output keyVaultName string = keyVault.name
output apimGatewayUrl string = apim.properties.gatewayUrl
output apimSubscriptionId string = apimSubscription.id
