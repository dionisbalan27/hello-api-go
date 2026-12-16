# hello-api-go

Panduan langkah demi langkah dari nol, termasuk semua masalah yang sempat muncul dan perbaikannya: [docs/PANDUAN-DEPLOY-AZURE.md](docs/PANDUAN-DEPLOY-AZURE.md).

Aplikasi hidup di: https://hello-api-go-dev.thankfulisland-969918a9.southeastasia.azurecontainerapps.io (environment dev; container berhenti saat tidak ada trafik, request pertama setelah idle butuh beberapa detik).

API Go satu endpoint yang dideploy ke **Azure Container Apps** lewat **GitHub Actions**, dengan infrastruktur sebagai kode (**Bicep**), image di **Azure Container Registry**, dan autentikasi pipeline ke Azure lewat **OIDC** tanpa menyimpan rahasia.

Setiap merge ke branch `ci/development` otomatis menjalankan test, build image, lalu deploy.

## Arsitektur

```
 developer ──push──▶ GitHub (ci/development)
                        │
                        ▼ GitHub Actions (OIDC, tanpa secret statis)
        ┌───────────────┼──────────────────┬──────────────────┐
        ▼               ▼                  ▼                  ▼
      test            infra            build-push           deploy
  go vet/test   az deployment group   docker build       az containerapp
  bicep lint    (infra/main.bicep)    push ke ACR         update --image
                        │                  │                  │
                        ▼                  ▼                  ▼
            ┌──────────────────── Azure: rg-hello-api-go-dev ────────────────────┐
            │  Log Analytics ◀── Container Apps Environment ── Container App     │
            │  Azure Container Registry ◀── AcrPull ── User-assigned Identity    │
            │  Key Vault (database-url) ◀── Secrets User ──┘                     │
            │  PostgreSQL Flexible Server ◀── DATABASE_URL ── Container App      │
            └────────────────────────────────────────────────────────────────────┘
                                                             │
                                            https://hello-api-go-dev.<hash>.<region>.azurecontainerapps.io
```

## Layanan Azure yang dipakai dan alasannya

| Layanan                        | Peran                                                      | Alasan                                                                                       |
| ------------------------------ | ---------------------------------------------------------- | -------------------------------------------------------------------------------------------- |
| Azure Container Apps           | Menjalankan container, ingress HTTPS, autoscale 0..N       | Serverless container tanpa mengelola cluster; alternatif ringan dari AKS + Helm              |
| Azure Container Registry       | Menyimpan image hasil pipeline                             | Registry privat di dalam Azure, tarik image lewat identitas tanpa password                   |
| User-assigned Managed Identity | Identitas container app untuk `AcrPull`                    | Tidak ada kredensial registry yang disimpan di app maupun pipeline                           |
| Log Analytics                  | Log stdout/stderr container dan metrik environment         | Observability bawaan Container Apps; query dengan KQL di portal                              |
| Microsoft Entra app + OIDC     | Identitas GitHub Actions, role terbatas di resource group  | Federated credential: GitHub menukar token OIDC ke Azure, tanpa client secret di GitHub      |
| Azure Database for PostgreSQL  | Flexible Server B1ms, PostgreSQL 16, database `app`        | Postgres terkelola paling murah; akses publik dibatasi ke layanan Azure lewat firewall       |
| Azure Key Vault (RBAC)         | Menyimpan secret `database-url`                            | Container app menarik secret lewat managed identity (Key Vault Secrets User); connection string tidak ada di env Bicep maupun log pipeline |
| API Management (Consumption)   | Gerbang API: subscription key `x-api-key`, rate limit, header | Pay-per-call, 1 juta panggilan pertama per bulan gratis, provisioning beberapa menit; tetap layak setelah trial. Tier Developer (~USD 50/bulan) hanya perlu bila ingin developer portal |
| Azure Monitor (action group + metric alert) | Alert CPU container app, respons 5xx, CPU PostgreSQL | Padanan alert Grafana; dibuat lewat Bicep sehingga ikut hidup saat environment dibangun ulang |
| Bicep                          | Mendefinisikan semua resource di atas                      | IaC resmi Azure, idempoten, dijalankan pipeline sehingga infra ikut ter-review lewat PR      |

## Endpoint

| Method | Path      | Keterangan                                        |
| ------ | --------- | ------------------------------------------------- |
| GET    | `/`       | `{"message":"Hello World","environment":"dev",…}` |
| GET    | `/health` | `{"status":"OK"}`, dipakai probe readiness/liveness |
| GET    | `/health/db` | `{"db":"ok"}` bila PostgreSQL terjangkau, 503 bila tidak |
| GET    | `/openapi.json` | Spesifikasi OpenAPI 3.0, sumber yang sama dipakai Bicep untuk mengimpor API ke APIM |
| GET    | `/notes`  | daftar note, id terbaru di atas                   |
| POST   | `/notes`  | body `{"title","body"}`, 201 + header `Location`; 400 bila title kosong atau > 100 |
| GET    | `/notes/{id}` | detail, 404 bila tidak ada                    |
| DELETE | `/notes/{id}` | 204, atau 404 bila tidak ada                  |

Port dari env `PORT` (default 3000), nama environment dari `APP_ENV`. `DATABASE_URL`
(format `postgres://user:pass@host:5432/db?sslmode=require`) mengaktifkan penyimpanan
PostgreSQL; bila kosong, notes disimpan di memori proses. Tabel `notes` dibuat otomatis
saat startup (`CREATE TABLE IF NOT EXISTS`).

## Pipeline (`.github/workflows/ci-development.yml`)

| Job          | Isi                                                                                                   |
| ------------ | ----------------------------------------------------------------------------------------------------- |
| `test`       | gofmt, go vet, go test, lint Bicep. Satu-satunya job yang jalan untuk pull request.                   |
| `infra`      | `az deployment group create` dengan `infra/main.bicep`. Idempoten; image yang sedang jalan dipertahankan. |
| `build-push` | Build Dockerfile, push ke ACR dengan tag `<sha8>` dan `development`, cache layer di GitHub.          |
| `deploy`     | `az containerapp update --image <acr>/hello-api-go:<sha8>`, tunggu revisi baru, smoke test `/health`, `/health/db`, `/notes`, lalu lewat gateway APIM dengan subscription key. |

Job `test` juga menjadi gate coverage (minimal 55%, angka tampil di summary run) dan menjalankan `go test -race`.

Workflow kedua, `teardown` (tab Actions → teardown → Run workflow, isi `hapus`), menghapus
resource group dev. Dependabot membuka PR mingguan untuk Go module, GitHub Actions, dan base image Docker.

## Siklus hidup environment

| Aksi | Cara | Lama |
| --- | --- | --- |
| Bangun pertama kali | `bootstrap.sh` sekali, isi secret, push ke `ci/development` | ~15 menit (APIM dan PostgreSQL yang paling lama) |
| Ubah kode atau infra | push ke `ci/development`; Bicep idempoten, hanya yang berbeda yang diubah | 5–8 menit |
| Bongkar | workflow `teardown`, lalu purge Key Vault dan APIM di Cloud Shell (perintahnya tercetak di summary) | ~5 menit |
| Bangun ulang | push ke `ci/development` lagi | ~15 menit |
| Pindah subscription | `bootstrap.sh` di subscription baru, ganti secret `AZURE_SUBSCRIPTION_ID`, push | ~20 menit |

Karena itu masa trial habis bukan masalah: yang bernilai ada di repo ini, bukan di resource yang sedang hidup.

Padanan dengan pipeline GitLab CI + Kubernetes pada umumnya: `.gitlab-ci.yml` ⇄ workflow ini; registry container lain ⇄ ACR; Helm upgrade ⇄ `az containerapp update`; readiness path ⇄ probe di Bicep.

## Setup sekali jalan

1. Buat repo GitHub `hello-api-go`, push branch `main` dan `ci/development`.
2. Buka https://shell.azure.com (Bash), unggah `infra/bootstrap.sh`, jalankan:

   ```
   bash bootstrap.sh <github-owner> hello-api-go dev
   ```

   Skrip hanya membuat yang tidak bisa dibuat pipeline sendiri: resource group `rg-hello-api-go-dev` dan app registration GitHub dengan federated credential untuk branch `ci/development` dan environment `development`, role Contributor + User Access Administrator terbatas di resource group itu. Nilai `AZURE_CLIENT_ID`, `AZURE_TENANT_ID`, `AZURE_SUBSCRIPTION_ID` dicetak di akhir.
3. Di GitHub: Settings → Secrets and variables → Actions, isi tiga secret itu plus `POSTGRES_ADMIN_PASSWORD` (buat sendiri, minimal 12 karakter, misalnya `openssl rand -base64 18`; nilainya hanya hidup di GitHub secret dan Key Vault). Settings → Environments, buat `development`.
4. Push ke `ci/development`. Run pertama membuat ACR, environment, identity, PostgreSQL, Key Vault, container app (image quickstart), lalu mengganti ke image hasil build. URL tercetak di summary job `deploy`, dan smoke test memastikan `/health/db` serta `POST`/`GET`/`DELETE /notes` jalan.

## API Management

Semua endpoint di atas juga tersedia lewat gateway APIM (URL ada di summary job `deploy`),
dengan header `x-api-key` berisi subscription key product `dev`. Tanpa key: 401.
Policy di `infra/apim-policy.xml`: rate limit 20 panggilan per 60 detik per subscription key
(`rate-limit`; tier Consumption menolak `rate-limit-by-key` dan `quota-by-key`), header
`X-Forwarded-Via` dan `X-Subscription-Id` ke backend, header `Server` dihapus dari respons.
Smoke test pipeline memastikan 401 tanpa key, 200 dengan key, dan 429 setelah 30 panggilan beruntun.
Dokumen policy divalidasi ketat oleh APIM: tidak boleh ada komentar di luar `<policies>`,
dan pesan penolakannya hanya terlihat di `az deployment operation group list` (bagian `details`).

Ambil key (Cloud Shell, sebagai pemilik subscription):

```
RG=rg-hello-api-go-dev
APIM=$(az apim list -g $RG --query "[0].name" -o tsv)
az rest --method post --url "https://management.azure.com/subscriptions/$(az account show --query id -o tsv)/resourceGroups/$RG/providers/Microsoft.ApiManagement/service/$APIM/subscriptions/dev-key/listSecrets?api-version=2023-05-01-preview" --query primaryKey -o tsv
GATEWAY=$(az apim show -g $RG -n $APIM --query gatewayUrl -o tsv)
curl -H "x-api-key: <key>" "$GATEWAY/notes"
```

Di portal: resource APIM → APIs → hello-api-go → tab Test untuk mencoba tiap operasi,
dan → Subscriptions untuk melihat atau mengganti key.

## Alert (Azure Monitor)

| Alert | Kondisi | Severity |
| --- | --- | --- |
| `alert-hello-api-go-dev-cpu` | CPU container app > 80% dari 0.25 vCPU, rata-rata 5 menit | 2 |
| `alert-hello-api-go-dev-5xx` | > 5 respons 5xx dalam 5 menit | 1 |
| `alert-hello-api-go-dev-pg-cpu` | CPU PostgreSQL > 80%, rata-rata 5 menit | 2 |

Semua menuju action group `ag-hello-api-go-dev`. Email penerima dari repository variable
`ALERT_EMAIL` (GitHub → Settings → Secrets and variables → Actions → Variables); bila kosong,
alert tetap tercatat di portal (Monitor → Alerts) tanpa email. Menguji alert 5xx: hentikan
PostgreSQL (`az postgres flexible-server stop`) lalu panggil `/health/db` enam kali.

## Jalankan lokal

```
go test ./...
go run .                       # tanpa DATABASE_URL: notes di memori
curl http://localhost:3000/
curl -X POST http://localhost:3000/notes -H 'Content-Type: application/json' -d '{"title":"coba","body":"isi"}'
curl http://localhost:3000/notes
```

Dengan PostgreSQL lokal: `DATABASE_URL=postgres://postgres:pass@localhost:5432/app?sslmode=disable go run .`
dan `TEST_DATABASE_URL=...` untuk menjalankan tes store PostgreSQL (tanpa itu tes tersebut di-skip).
Di CI, tes ini selalu jalan: job `test` menyalakan service container `postgres:16-alpine`.

Dengan Docker:

```
docker build -t hello-api-go .
docker run --rm -p 3000:3000 hello-api-go
```

## Biaya

Container Apps consumption plan punya kuota gratis bulanan (180.000 vCPU-detik, 360.000 GiB-detik, 2 juta request); `minReplicas: 0` untuk dev membuat container berhenti saat tidak ada trafik. ACR Basic sekitar USD 5 per bulan, Log Analytics gratis sampai 5 GB per bulan. PostgreSQL Flexible Server B1ms sekitar USD 13 per bulan plus storage 32 GB sekitar USD 4 (akun baru dapat 750 jam B1ms gratis selama 12 bulan); server tidak bisa scale ke nol, jadi ini komponen termahal. Key Vault standard hampir gratis (per 10.000 operasi). Hapus semuanya dengan `az group delete --name rg-hello-api-go-dev`, lalu `az keyvault purge --name <nama-kv>` karena Key Vault punya soft delete 7 hari dan namanya tetap terpakai sampai di-purge.

## Setelah masa trial berakhir

Tidak ada yang perlu "diselamatkan" dari Azure: seluruh environment adalah hasil dari
`infra/main.bicep` + workflow, dan bisa dibangun ulang dalam sekitar 15 menit.

| Tetap ada setelah trial | Hilang bersama subscription |
| --- | --- |
| Repo ini: kode, Bicep, policy APIM, workflow, dokumen | Semua resource di `rg-hello-api-go-dev` (container app, ACR dan image, Postgres dan datanya, Key Vault, APIM, alert) |
| GitHub secret `AZURE_CLIENT_ID`, `AZURE_TENANT_ID`, `POSTGRES_ADMIN_PASSWORD`, variable `ALERT_EMAIL` | GitHub secret `AZURE_SUBSCRIPTION_ID` (nilainya berubah bila subscription baru) |
| Tenant Entra ID beserta app registration `github-hello-api-go-dev` dan federated credential-nya | Role assignment identitas itu di resource group |

Dua jalur lanjut:

1. **Upgrade subscription yang sama ke pay-as-you-go** (Cost Management → Upgrade). Resource dipulihkan, pipeline jalan tanpa perubahan. Kuota "12 bulan gratis" (termasuk 750 jam B1ms PostgreSQL) dan "selalu gratis" (Container Apps, APIM Consumption 1 juta panggilan, Log Analytics 5 GB) tetap berlaku dihitung dari tanggal pembuatan akun.
2. **Subscription baru** (misalnya Azure for Students atau subscription lain): jalankan ulang `infra/bootstrap.sh <owner> hello-api-go dev` di Cloud Shell subscription itu, ganti secret `AZURE_SUBSCRIPTION_ID`, push ke `ci/development`. Bootstrap hanya menambah role di resource group baru; app registration dan federated credential yang lama dipakai lagi.

Yang perlu diambil sebelum subscription mati, kalau memang dibutuhkan: data di tabel `notes`
(`pg_dump` dari laptop setelah menambah IP di firewall), dan screenshot portal untuk catatan belajar.

## Pengembangan berikutnya

- Environment `prod` dengan parameter `environmentName=prod` (min 1 replica, max 3) dan approval manual di environment GitHub.
- Application Insights lewat OpenTelemetry untuk trace dan metrik aplikasi.
- Policy APIM lanjutan: validasi JWT (Entra ID), cache respons, transformasi header; developer portal perlu tier Developer.
- Migrasi skema sebagai langkah deploy terpisah (bukan `CREATE TABLE IF NOT EXISTS` saat startup) begitu ada lebih dari satu replika.
- Custom domain dan sertifikat terkelola di Container Apps.
- Setelah subscription di-upgrade: pindahkan PostgreSQL ke region yang sama dengan aplikasi (`POSTGRES_LOCATION=southeastasia`). Nama server ikut hash region, jadi server baru dibuat; pindahkan data dengan `pg_dump`/`pg_restore`, lalu hapus server lama.
