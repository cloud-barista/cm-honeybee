# 데이터 소스 수집 (fs / db / minio)

이 문서는 cm-centipede가 데이터 마이그레이션에 사용하는 **데이터 소스**를 cm-honeybee에 등록하고 수집하는 방법을 설명합니다. 데이터 소스는 파일시스템(`fs`), 데이터베이스(`db`), S3 호환 오브젝트 스토리지(`minio`) 세 가지입니다.

## 1. 개요

| 타입 | 수집 대상 |
|------|----------|
| `fs` | SSH 호스트의 파일시스템 |
| `db` | DBMS 서버 (자체 운영 DBMS, CSP 관리형 DB 서비스 모두 포함) |
| `minio` | S3 호환 오브젝트 스토리지 엔드포인트 |

- 커넥션은 접속 정보와 자격증명을 직접 가집니다. 단, `minio`의 엔드포인트는 소스 그룹의 `provider_name`·`region_name`에서 정해집니다.
- **스캔 대상은 커넥션의 속성**입니다(`fs_scan_path`, `os_scan_bucket`·`os_scan_prefix`, `db_name`·`db_pg_schema`).
  그룹 단위 import 한 번으로 각 커넥션이 자기 대상을 수집합니다. 커넥션 하나에는 수집 결과가 하나만 저장되며, 다시 수집하면 덮어씁니다.

수집이 실행되는 위치는 커넥션의 접근 방식으로 정해집니다.

| 타입 | 접근 방식 | 수집 실행 위치 |
|------|----------|---------------|
| `fs` | (항상 SSH) | 대상 호스트의 에이전트 |
| `db` | `db_access_type: direct` | honeybee 서버가 DB에 직접 접속 |
| | `db_access_type: ssh-tunnel` | SSH 호스트의 에이전트가 DB에 접속 |
| `minio` | `os_access_type: direct` | honeybee 서버가 엔드포인트에 직접 접속 |
| | `os_access_type: ssh-tunnel` | SSH 호스트의 에이전트가 엔드포인트에 접속 |

`ssh-tunnel`은 DB나 엔드포인트가 SSH 호스트에서만 닿는 경우에 씁니다. `db_host`·`os_endpoint`는 그 SSH 호스트 기준으로 해석됩니다.

## 2. 소스 그룹 등록

### 2.1 `fs` 소스 그룹

추가 필드가 없습니다. `provider_name`·`region_name`은 쓰지 않습니다.

```shell
curl -X 'POST' \
  'http://127.0.0.1:8081/honeybee/source_group' \
  -H 'Content-Type: application/json' \
  -d '{
    "name": "fs-group",
    "description": "file servers",
    "type": "fs"
  }'
```

### 2.2 `db` 소스 그룹

`provider_name`이 **필수**입니다. 데이터베이스가 어디에 있는지 기록하는 값이며, 접속에는 쓰이지 않습니다
(cm-centipede가 타겟을 고를 때 참고합니다). 직접 운영하는 DB는 `onprem`을 **명시**합니다.
`region_name`은 쓰지 않습니다.

```shell
curl -X 'POST' \
  'http://127.0.0.1:8081/honeybee/source_group' \
  -H 'Content-Type: application/json' \
  -d '{
    "name": "db-group",
    "type": "db",
    "provider_name": "onprem"
  }'
```

### 2.3 `minio` 소스 그룹

`provider_name`이 **필수**이고, 그룹에 속한 모든 커넥션의 S3 엔드포인트가 이 값과 `region_name`으로 정해집니다.
아래 provider는 `region_name`도 필수입니다: `aws`, `alibaba`, `tencent`, `ncp`, `nhn`, `ibm`, `gcp`.

```shell
curl -X 'POST' \
  'http://127.0.0.1:8081/honeybee/source_group' \
  -H 'Content-Type: application/json' \
  -d '{
    "name": "minio-aws-seoul",
    "type": "minio",
    "provider_name": "aws",
    "region_name": "ap-northeast-2"
  }'
```

### 2.4 공통 규칙

- `provider_name`으로 받는 값(11종): `aws`, `alibaba`, `tencent`, `ncp`, `nhn`, `ibm`, `gcp`, `kt`, `azure`, `openstack`, `onprem`.
  그 밖의 값은 400입니다.
- `provider_name`·`region_name`은 앞뒤 공백을 지우고 **소문자로 저장**합니다.
- `PUT /source_group/{sgID}`로 `provider_name`은 바꿀 수 없습니다. `minio` 그룹의 `region_name`을 바꾸면 provider 기준으로 다시 검사합니다.

| 오류 | 응답 |
|------|------|
| `db`·`minio`에 `provider_name` 없음 | 400 `provider_name is required for db source group.` / `... for minio source group.` |
| 목록에 없는 provider | 400 `unsupported provider_name '<값>'. (must be one of aws, alibaba, ...)` |
| `minio`에서 `region_name`이 필요한 provider인데 비어 있음 | 400 `region_name is required for provider '<provider>'.` |

## 3. 커넥션 등록

`POST /source_group/{sgID}/connection_info`로 등록합니다. 요청 본문의 모양은 그룹 타입에 따라 다릅니다.

### 3.0 SSH 인증은 개인키만 받습니다

`fs` 커넥션과, `db`·`minio`의 `ssh-tunnel` 커넥션은 **개인키(`private_key`)로만** 인증합니다.
cm-centipede가 마이그레이션할 때 같은 호스트에 개인키로만 접속하므로, 비밀번호로 등록된 커넥션은 honeybee에서는 수집되어도 centipede에서는 실패하기 때문입니다.

- `password`를 보내면 400 `password is not allowed; use private_key`
- `private_key`가 비었거나 `"-"`이면 400 `private_key is empty`
- 키는 등록할 때 파싱합니다. 인증에 쓸 수 없는 키는 400 `private_key is invalid (...)`

### 3.1 `fs` 커넥션

에이전트가 자동으로 설치됩니다.

```shell
curl -X 'POST' \
  'http://127.0.0.1:8081/honeybee/source_group/{sgID}/connection_info' \
  -H 'Content-Type: application/json' \
  -d '{
    "name": "nfs-01",
    "ip_address": "192.0.2.10",
    "ssh_port": "22",
    "user": "ubuntu",
    "private_key": "$SSH_PRIVATE_KEY",
    "fs_scan_path": "/data"
  }'
```

| 필드 | 필수 | 설명 |
|------|------|------|
| `ip_address` | O | SSH 호스트 |
| `ssh_port` | O | SSH 포트 |
| `user` | O | SSH 계정 |
| `private_key` | O | SSH 개인키 |
| `fs_scan_path` | | 수집할 경로. **절대 경로만** 받습니다. 비우면 `/home`. 호스트 전체가 필요하면 `/`를 명시합니다 |

`resource_type`은 받지 않습니다. `fs` 그룹에는 VM/k8s 구분이 없습니다.

### 3.2 `db` 커넥션

```shell
# direct: honeybee 서버가 DB에 직접 접속
curl -X 'POST' \
  'http://127.0.0.1:8081/honeybee/source_group/{sgID}/connection_info' \
  -H 'Content-Type: application/json' \
  -d '{
    "name": "pg-main",
    "db_type": "postgresql",
    "db_host": "10.0.0.5",
    "db_port": "5432",
    "db_username": "inspector",
    "db_password": "$DB_PASSWORD",
    "db_name": "sales",
    "db_pg_schema": ["public", "billing"],
    "db_tls_mode": "require"
  }'

# ssh-tunnel: SSH 호스트의 에이전트가 DB에 접속 (db_host는 SSH 호스트 기준)
curl -X 'POST' \
  'http://127.0.0.1:8081/honeybee/source_group/{sgID}/connection_info' \
  -H 'Content-Type: application/json' \
  -d '{
    "name": "mysql-internal",
    "db_type": "mysql",
    "db_access_type": "ssh-tunnel",
    "db_host": "127.0.0.1",
    "db_port": "3306",
    "db_username": "root",
    "db_password": "$DB_PASSWORD",
    "ip_address": "192.0.2.20",
    "user": "ubuntu",
    "private_key": "$SSH_PRIVATE_KEY"
  }'
```

| 필드 | 필수 | 설명 |
|------|------|------|
| `db_type` | O | `mysql` \| `mariadb` \| `postgresql` \| `mongodb` |
| `db_host` | O | DB 호스트 |
| `db_port` | O | DB 포트 (1~65535) |
| `db_username` | O | DB 계정 |
| `db_password` | O | DB 비밀번호 (OpenBao 저장) |
| `db_name` | | 수집할 DB. **비우면 서버의 모든 사용자 DB**를 수집합니다 |
| `db_access_type` | | `direct`(기본) \| `ssh-tunnel` |
| `db_connect_timeout` | | 접속 타임아웃(초). 0 이상 |
| `db_tls_mode` | | `disable`(빈 값과 같음) \| `prefer` \| `require` \| `verify-ca` \| `verify-full` |
| `db_tls_ca_pem` | | `verify-ca`·`verify-full`에서 쓰는 CA 인증서(PEM). 공개값이라 평문 저장 |
| `db_auth_source` | | MongoDB 인증 DB. 비우면 드라이버 기본값(`admin`). 평문 저장 |
| `db_pg_schema` | | PostgreSQL에서 수집할 스키마 목록. 비우면 모든 사용자 스키마 |
| `ip_address`·`ssh_port`·`user`·`private_key` | `ssh-tunnel`일 때 | SSH 호스트. `ssh_port` 기본값 `22` |

- `direct`에서는 요청에 SSH 필드가 있어도 **저장하지 않습니다.**
- `db_pg_schema` 규칙: `db_type`이 `postgresql`이 아니면 400, `db_name`이 비어 있으면 400(전체 DB 수집에는 스키마를 지정할 수 없습니다), 빈 이름·중복 이름은 400.
  스키마 이름 자체의 규칙(길이·문자·`pg_` 시스템 스키마)은 수집 시점에 라이브러리가 검사합니다.
- TLS 모드와 CA 조합(검증하지 않는 모드에 CA를 준 경우, MongoDB + `prefer` 등)은 수집 시점에 접속 전에 거부됩니다.

### 3.3 `minio` 커넥션

```shell
# direct, aws (엔드포인트는 그룹의 provider·region에서 정해짐)
curl -X 'POST' \
  'http://127.0.0.1:8081/honeybee/source_group/{sgID}/connection_info' \
  -H 'Content-Type: application/json' \
  -d '{
    "name": "bucket-logs",
    "os_access_key_id": "$ACCESS_KEY",
    "os_secret_access_key": "$SECRET_KEY",
    "os_scan_bucket": "my-logs",
    "os_scan_prefix": "2026/"
  }'

# direct, onprem MinIO (os_endpoint 필수)
curl -X 'POST' \
  'http://127.0.0.1:8081/honeybee/source_group/{sgID}/connection_info' \
  -H 'Content-Type: application/json' \
  -d '{
    "name": "minio-local",
    "os_endpoint": "http://10.0.0.7:9000",
    "os_access_key_id": "$ACCESS_KEY",
    "os_secret_access_key": "$SECRET_KEY",
    "os_scan_bucket": "backup"
  }'
```

| 필드 | 필수 | 설명 |
|------|------|------|
| `os_access_key_id` | O | 액세스 키 (OpenBao 저장). `azure`에서는 **스토리지 계정 이름** |
| `os_secret_access_key` | O | 시크릿 키 (OpenBao 저장) |
| `os_scan_bucket` | O | 수집할 버킷. `/`를 포함할 수 없습니다 |
| `os_scan_prefix` | | 버킷 안의 prefix. 비우면 버킷 전체. 앞쪽 `/`는 제거해서 저장 |
| `os_endpoint` | provider별 | 아래 표 참조. 호스트(`host[:port]`) 또는 `http(s)://` URL. 경로·쿼리는 400 |
| `os_use_ssl` | | `onprem`·`openstack`에서 `os_endpoint`에 스킴이 없을 때 TLS 사용 여부 |
| `os_access_type` | | `direct`(기본) \| `ssh-tunnel` |
| `ip_address`·`ssh_port`·`user`·`private_key` | `ssh-tunnel`일 때 | SSH 호스트. `ssh_port` 기본값 `22` |

커넥션에는 리전 필드가 없습니다. 리전은 소스 그룹의 `region_name` 하나뿐입니다.

**provider별 엔드포인트**

| provider | 엔드포인트 | 서명 리전 | `os_endpoint` |
|----------|-----------|----------|---------------|
| `aws` | `s3.<region>.amazonaws.com` | `region_name` | 선택 (지정하면 덮어씀) |
| `alibaba` | `oss-<region>.aliyuncs.com` | 자동 확인 | 선택 |
| `tencent` | `cos.<region>.myqcloud.com` (DNS 방식 버킷 주소) | `region_name` | 선택 |
| `ncp` | `<region>.object.ncloudstorage.com` | 자동 확인 | 선택 |
| `nhn` | `<region>-api-object-storage.nhncloudservice.com` | `region_name` | 선택 |
| `ibm` | `s3.<region>.cloud-object-storage.appdomain.cloud` | 자동 확인 | 선택 |
| `gcp` | `storage.googleapis.com` (HMAC 키 필요) | `region_name` | 선택 |
| `kt` | `obj-e-1.ktcloud.com` | 자동 확인 | 선택 |
| `azure` | `<os_access_key_id>.blob.core.windows.net` | - | **무시** |
| `openstack`, `onprem` | `os_endpoint` 그대로 | 자동 확인 | **필수** |

- 리전은 그룹의 `region_name`을 씁니다.
- "자동 확인"은 서명 리전을 비워 두고, 클라이언트가 버킷에 `?location`을 물어 받은 리전으로 서명하는 방식입니다.
  호스트의 리전 표기와 서명 리전이 다른 provider(NCP: `kr` 호스트, `kr-standard` 서명)를 다루기 위한 것입니다.
  키에 `?location` 권한이 없으면 `us-east-1`로 서명되어 실패할 수 있습니다.
- TLS는 기본으로 켜집니다. `os_endpoint`가 `http://`로 시작하면 TLS를 쓰지 않고, `https://`로 시작하면 TLS를 씁니다. 스킴이 있으면 provider의 기본값과 `os_use_ssl`보다 우선합니다.

### 3.4 등록 결과

```json
{
  "id": "6f1c...",
  "name": "pg-main",
  "source_group_id": "b9e8...",
  "db_type": "postgresql",
  "db_access_type": "direct",
  "db_host": "10.0.0.5",
  "db_port": "5432",
  "db_username": "XXXXXXXX...=",
  "db_name": "sales",
  "db_tls_mode": "require",
  "db_pg_schema": ["public", "billing"],
  "connection_status": "success",
  "connection_failed_message": "",
  "agent_status": "failed",
  "agent_failed_message": "agent-based collection is not applicable to direct db connections"
}
```

- **비밀값**: `db_password`, `os_access_key_id`, `os_secret_access_key`, SSH `private_key`는 OpenBao에 저장되고 DB 행에는 남지 않습니다.
  응답의 `db_username`, `db_password`, `os_access_key_id`, `os_secret_access_key`는 SSH 필드와 같이 RSA 암호문으로 나갑니다.
  OpenBao가 비활성이면 등록이 거부됩니다.
- **`connection_status`**: 수집이 실행될 위치에서 확인한 TCP 도달 여부입니다.
  `db`는 `db_host:db_port`, `minio`는 해석한 엔드포인트(포트가 없으면 443/80)를 확인합니다.
  `direct`는 서버에서, `ssh-tunnel`은 SSH 호스트에서 확인합니다. 타임아웃은 `db_connect_timeout` 또는 5초입니다.
  자격증명이 맞는지는 확인하지 않습니다. 확인되는 시점은 import입니다.
- **`agent_status`**: `fs`와 `ssh-tunnel` 커넥션은 에이전트를 설치하고 그 결과를 기록합니다.
  `direct` 커넥션은 에이전트를 쓰지 않으므로 `failed`와 다음 안내 문구로 표시합니다(온프레미스 k8s 커넥션과 같은 방식).
  - `agent-based collection is not applicable to direct db connections`
  - `agent-based collection is not applicable to direct object storage connections`

  > ⚠ 이 때문에 정상적인 `direct` 커넥션도 그룹 응답의 `count_agent_failed`에 포함됩니다.

### 3.5 커넥션 수정 (`PUT .../connection_info/{connID}`)

대부분의 필드는 **빈 값을 보내면 기존 값을 유지**합니다. 예외는 아래와 같습니다.

| 필드 | 동작 |
|------|------|
| `db_tls_mode`, `db_tls_ca_pem` | **보낸 그대로 반영**. 생략하면 `disable`·빈 값이 됩니다 |
| `db_pg_schema` | **보낸 그대로 반영**. 생략하면 모든 사용자 스키마로 돌아갑니다 |
| `os_use_ssl` | 생략하면 `false`가 됩니다 |
| `os_scan_prefix` | 빈 값은 변경 없음. **`"/"`를 보내면 prefix를 해제**(버킷 전체)합니다 |
| `password` | `fs`·`ssh-tunnel` 커넥션에서는 받지 않습니다(400). 규칙 도입 전에 저장된 비밀번호는 수정할 때 지워집니다 |

- `db_type`, `db_access_type`, `db_port`, `db_tls_mode`, `fs_scan_path`, `os_scan_bucket`에 잘못된 값을 보내면 400입니다.
- 키 전용 검사는 **병합이 끝난 값**으로 합니다. 저장된 키를 그대로 쓰는 요청이나 `direct` → `ssh-tunnel` 전환도 같은 검사를 받습니다.
  비밀번호로만 등록된 기존 커넥션은 키를 함께 보내야 수정됩니다.
- `db_name`은 빈 값이 "변경 없음"이라 **지울 수 없습니다.** "전체 DB 수집"으로 되돌리려면 커넥션을 다시 만듭니다.

**스캔 대상이 바뀌면 기존 수집 결과가 `stale`이 됩니다**

| 그룹 | 스캔 대상 필드 | `stale`이 되는 결과 |
|------|---------------|---------------------|
| `fs` | `fs_scan_path` | 파일시스템 수집 결과 |
| `minio` | `os_scan_bucket`, `os_scan_prefix` | 오브젝트 스토리지 수집 결과 |
| `db` | `db_type`, `db_name`, `db_pg_schema` | DB 수집 결과 |

- 같은 값을 다시 보내면 바뀌지 않습니다. `db_pg_schema`는 순서와 무관하게 집합으로 비교합니다.
- 주소 필드(`ip_address`, `os_endpoint`, `db_host`, `db_port`)를 바꾸는 것은 `stale` 대상이 아닙니다. 다른 소스를 가리키게 하려면 커넥션을 새로 만드는 것이 맞습니다.
- `stale` 결과는 조회에서 거부되고, 다시 import에 성공하면 해소됩니다.

## 4. 수집 (import)

기준 경로: `/honeybee/source_group/{sgID}`

| 대상 | 커넥션 하나 | 그룹 전체 |
|------|------------|----------|
| 파일시스템 | `POST connection_info/{connID}/import/fs` | `POST import/fs` |
| 오브젝트 스토리지 | `POST connection_info/{connID}/import/objectstorage` | `POST import/objectstorage` |
| DB | `POST connection_info/{connID}/import/db` | `POST import/db` |

```shell
curl -X 'POST' \
  'http://127.0.0.1:8081/honeybee/source_group/{sgID}/import/fs' \
  -H 'Content-Type: application/json' \
  -d '{ "max_depth": 3, "metric": { "total_size": true, "file_count": true } }'
```

요청 본문은 모두 **선택**입니다. 스캔 대상은 커넥션에서 오므로, 본문에는 수집을 얼마나 자세히 할지만 담습니다.
그룹 import에서는 같은 본문이 모든 커넥션에 적용됩니다.

### 4.1 요청 본문

**`import/fs`** — `{ "max_depth": int, "metric": {...} }`

- `max_depth`: 0 또는 생략하면 깊이 제한 없음
- `metric` (모두 `bool`, 생략하면 라이브러리 기본값): `total_size`, `file_count`, `extension_count`, `folder_mod_time`, `folder_perms`, `folder_file_count`, `folder_file_size`
  - 기본값은 `folder_mod_time`·`folder_perms`만 켜져 있습니다. 끄려면 `false`를 명시합니다.

**`import/objectstorage`** — `{ "metric": {...} }`

- `metric`: `total_size`, `object_count`, `extension_count`, `prefix_mod_time`, `prefix_object_count`, `prefix_object_size`

**`import/db`** — `{ "metric": {...} }`

`metric`은 커넥션의 `db_type`에 해당하는 항목만 적용되고 나머지는 무시됩니다.

| 엔진 | 항목 |
|------|------|
| 전체 | `row_count_exact`, `columns`, `indexes`, `views` |
| MySQL · MariaDB · PostgreSQL | `foreign_keys`, `functions`, `procedures`, `triggers` |
| MySQL · MariaDB | `events` |
| PostgreSQL | `materialized_views`, `sequences`, `types`, `extensions`, `rules` |
| MongoDB | `validators`, `sample_size`(정수) |

### 4.2 대상 검사

import는 수집 기록을 만들기 전에 다음을 검사하고, 어긋나면 400을 반환합니다.

| import | 거부 조건 | 메시지 |
|--------|----------|--------|
| `fs` | 그룹 타입이 `fs`가 아님 | `filesystem inspection is supported only for fs source group` |
| `objectstorage` | `csp` 그룹 | `object storage inspection is not supported for csp source group` |
| | 그 밖에 `minio`가 아닌 그룹 | `object storage inspection is supported only for minio source group` |
| `db` | `csp` 그룹 | `database inspection is not supported for csp source group` |
| | 그 밖에 `db`가 아닌 그룹 | `database inspection is supported only for db source group` |
| 공통 | URL의 커넥션이 그 그룹 소속이 아님 | `connection <connID> does not belong to source group <sgID>` |

### 4.3 응답과 상태값

커넥션 import는 저장된 기록을, 그룹 import는 그 배열을 반환합니다.

```json
{
  "connection_id": "6f1c...",
  "db_data": "{\"databases\":[...]}",
  "status": "partial",
  "saved_time": "2026-12-07T10:00:00Z"
}
```

| 대상 | 수집 데이터 필드 | 추가 필드 |
|------|-----------------|----------|
| 파일시스템 | `fs_data` | |
| 오브젝트 스토리지 | `os_data` | `bucket` (수집 당시 버킷) |
| DB | `db_data` | |

| `status` | 뜻 |
|----------|-----|
| `importing` | 수집 중 |
| `success` | 수집 성공 |
| `partial` | **DB만 해당.** 일부 DB는 수집하고 일부는 권한 등의 이유로 건너뜀 |
| `failed` | 수집 실패. 이전에 성공한 데이터는 덮어쓰지 않습니다. 단, DB가 한 건도 수집되지 않은 경우에는 DB별 실패 이유를 남기기 위해 `skipped` 목록을 저장합니다 |
| `stale` | 스캔 대상이 바뀌어 저장된 결과가 현재 대상과 맞지 않음. 재수집이 실패해도 `stale`이 유지되고, 성공해야 풀립니다 |

**DB 수집 동작**

- `db_name`이 있으면 그 DB 하나, 없으면 서버의 모든 사용자 DB를 수집합니다.
- 결과는 `{ "databases": [...], "skipped": [{ "database", "error" }] }` 형태로 저장됩니다.
  DB가 하나여도 `databases`는 배열입니다.
- 한 DB도 수집하지 못하면 `failed`로 기록하고 400을 반환합니다. 메시지에 `db_name`을 지정하라는 안내가 붙습니다.

**그룹 import**

- 커넥션을 **순서대로** 수집합니다. DB는 커넥션 하나가 서버 하나이고 서버마다 여러 DB에 접속하므로, 병렬로 돌리지 않습니다.
- 커넥션 하나라도 실패하면 **그 자리에서 400을 반환**하고 나머지는 수집하지 않습니다.

## 5. 저장 정보 조회 (get)

기준 경로: `/honeybee/source_group/{sgID}`

| 대상 | 커넥션 하나 | 그룹 전체 |
|------|------------|----------|
| 파일시스템 | `GET connection_info/{connID}/fs` | `GET fs` |
| 오브젝트 스토리지 | `GET connection_info/{connID}/objectstorage` | `GET objectstorage` |
| DB | `GET connection_info/{connID}/db` | `GET db` |

```shell
curl 'http://127.0.0.1:8081/honeybee/source_group/{sgID}/fs'
```

| 대상 | 커넥션 응답 | 그룹 응답 |
|------|------------|----------|
| 파일시스템 | `FSInfo` | `{ "file_systems": [FSInfo, ...] }` |
| 오브젝트 스토리지 | `ObjectStorageInfo` | `{ "object_storages": [ObjectStorageInfo, ...] }` |
| DB | `{ "databases": [...], "skipped": [...] }` | `{ "servers": [{ "databases", "skipped" }, ...] }` |

커넥션 응답 예시 (파일시스템):

```json
{
  "path": "/data",
  "isMount": false,
  "totalSize": 52428800,
  "fileCount": 120,
  "extensionCounts": { ".log": 100, ".txt": 20 },
  "folders": [
    { "path": "/data/app", "isMount": false, "modTime": "2026-12-01T09:00:00Z", "permissions": "drwxr-xr-x" }
  ]
}
```

- 수집 결과의 키는 camelCase입니다(요청·커넥션 필드는 snake_case).
- `metric`으로 선택하지 않은 항목은 0이 아니라 **키 자체가 없습니다.**
- `extensionCounts`의 키에는 점이 붙습니다(`.log`).
- 오브젝트 스토리지는 `isMount`가 없고, `folders[]` 항목이 `key`, `lastModified`, `objectCount`, `size`입니다.
- `stale` 결과는 400으로 **거부**합니다. 응답 모델에 상태 필드가 없어 소비자가 알아챌 방법이 없기 때문입니다.
  - `The filesystem information was collected for a different scan path. Run the import again.`
  - `The object storage information was collected for a different bucket or prefix. Run the import again.`
  - `The database information was collected for a different database or schema selection. Run the import again.`
- `partial` DB 결과는 거부하지 않습니다. 같은 대상에서 수집한 결과이며, 빠진 DB는 `skipped`에 남습니다.
- 그룹 조회는 수집되지 않았거나, 읽을 수 없거나, `stale`인 커넥션을 **결과에서 빼고** 나머지를 반환합니다.

## 6. 정제 조회 (refined)

기준 경로: `/honeybee/source_group/{sgID}`

| 대상 | 커넥션 하나 | 그룹 전체 |
|------|------------|----------|
| 파일시스템 | `GET connection_info/{connID}/fs/refined` | `GET fs/refined` |
| 오브젝트 스토리지 | `GET connection_info/{connID}/objectstorage/refined` | `GET objectstorage/refined` |
| DB | `GET connection_info/{connID}/db/refined` | `GET db/refined` |

```shell
curl 'http://127.0.0.1:8081/honeybee/source_group/{sgID}/db/refined'
```

정제 모델은 cm-centipede의 `dmdl` 모듈(`source-model`)에 정의되어 있고, honeybee와 centipede가 같은 정의를 씁니다.
커넥션 하나를 조회해도 그룹 조회와 같은 래퍼로 반환합니다.

```json
{
  "sourceDataMigrationModel": {
    "fileSystems": [
      {
        "connection": { "source": "honeybee", "honeybee": { "connectionId": "6f1c..." } },
        "path": "/data",
        "isMount": false,
        "folders": [ ... ]
      }
    ],
    "objectStorages": [
      {
        "connection": { "source": "honeybee", "honeybee": { "connectionId": "8a2d..." } },
        "path": "my-logs/2026/",
        "folders": [ ... ]
      }
    ],
    "databases": [
      {
        "connection": { "source": "honeybee", "honeybee": { "connectionId": "c41e..." } },
        "databases": [
          {
            "serverVersion": "16.4",
            "database": "sales",
            "totalSize": 1048576,
            "tableCount": 12,
            "pgSchema": [ ... ],
            "tables": [ ... ]
          }
        ]
      }
    ]
  }
}
```

- 각 항목의 `connection`은 honeybee 커넥션 ID입니다. centipede는 이 ID로 커넥션을 조회해 접속 정보를 얻습니다.
- 조회(get) 결과에 `connection`을 붙인 것이 정제 모델입니다. 값을 바꾸거나 줄이지 않습니다.
- `fileSystems`, `objectStorages`, `databases`는 해당 엔드포인트의 것만 채워집니다. 나머지 키는 `null`이 아니라 생략됩니다.
- DB는 커넥션(서버) 하나가 항목 하나이고, 그 안의 `databases[]`에 DB 목록이 들어갑니다. `skipped`는 정제 모델에 나오지 않습니다.
- PostgreSQL의 `tables[].name`은 스키마가 없는 이름입니다. 테이블은 `(pgSchema, name)` 쌍으로 식별합니다.
- `stale`이거나 수집되지 않은 커넥션은 그룹 결과에서 빠지고, 커넥션 단위 조회에서는 400입니다.
