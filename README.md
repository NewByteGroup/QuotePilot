<div align="center">

# QuotePilot

**Precificação autônoma de frete internacional para o comércio exterior.**

O pedido de cotação chega na caixa de entrada. A proposta sai em minutos — com matemática determinística e trilha de auditoria completa.

[![Hack Brasil 2026](https://img.shields.io/badge/Hack%20Brasil%202026-NewByte-8C53FF)](https://github.com/NewByteGroup)
[![Status](https://img.shields.io/badge/status-MVP%20%E2%80%94%20Entrega%20Hack%20Brasil-16A34A)](#como-testar-guia-para-a-banca--hack-brasil-2026)
[![License](https://img.shields.io/badge/license-Apache%202.0-2563EB)](LICENSE)
[![Made by NewByte](https://img.shields.io/badge/made%20by-NewByte-111827)](https://github.com/NewByteGroup)

</div>

---

> [!TIP]
> **Entrega Hack Brasil 2026:** o código-fonte completo, migrations, testes e pipelines estão na branch **[`develop`](https://github.com/NewByteGroup/QuotePilot/tree/develop)**.

## O que é o QuotePilot

O **QuotePilot** é um SaaS B2B multi-tenant (*Inbox-to-Quote*) criado pelo time **NewByte** no **Hack Brasil 2026** para agentes de carga (*freight forwarders*) e NVOCCs, validado em piloto com 4 empresas reais de comércio exterior.

Ele monitora a caixa de entrada de cotações da empresa, transforma um pedido de cotação (RFQ) desestruturado em um embarque estruturado, combina tarifas negociadas, ofertas de armadores e PTAX do dia, e gera uma proposta comercial em PDF com memória de cálculo auditável linha a linha para aprovação humana em um clique.

O princípio central do projeto é separar **extração probabilística por IA** de **precificação determinística em `Decimal`**: o modelo de linguagem lê o e-mail e aponta evidências literais com grau de confiança; o motor financeiro em Go calcula custos, câmbio e margem sem *floats* e sem aritmética de LLM, vinculando cada número do PDF final à tarifa, ao snapshot de PTAX e à oferta de armador que o originaram.

## O problema

Um pedido de cotação real chega como texto livre em português/inglês, muitas vezes em cadeias de encaminhamento e com campos incompletos. Para responder com margem segura, o analista abre portais de armadores, tabelas de tarifas, avisos de sobretaxas e cotações de câmbio — para cada embarque.

| Gargalo | Cenário atual no mercado |
|---|---|
| **Cotações lentas** | 24–48 h para responder. O importador/exportador fecha com quem responde primeiro. |
| **Tarifas vencidas** | Uso manual de tabela expirada gera venda com margem negativa. |
| **Câmbio e spread incorretos** | PTAX pura não reflete o dólar operacional/armador; o spread corrói a margem no fechamento. |
| **Retrabalho manual** | 2–4 h redigitando o mesmo pedido em planilhas, sem histórico comparável ou trilha de auditoria. |

## Como testar (Guia para a Banca — Hack Brasil 2026)

### 1. Acesso ao painel web

Acesse o ambiente de demonstração pela URL abaixo e entre na tela de login (`/login`), que utiliza autenticação por e-mail e senha (com suporte também a recuperação de senha e *magic link* via cookie `HttpOnly`).

> [!NOTE]
> Conta de avaliação temporária dedicada à banca do **Hack Brasil 2026** (ambiente `dev`).

| Campo | Valor |
|---|---|
| **URL do painel** | `https://app.quotepilot.dev.newbyte.online/login` |
| **E-mail** | `hackbrasil@newbyte.online` |
| **Senha temporária** | `quotepilot-hackbrasil-credencial.IzDFoRyf` |
| **E-mail de entrada de cotações (Inbound RFQ)** | `hackbrasil@in-dev.newbyte.online` |

### 2. Como enviar um e-mail de cotação (RFQ) para testar o fluxo completo

De qualquer cliente de e-mail, envie uma mensagem em **texto simples** para **`hackbrasil@in-dev.newbyte.online`**. O webhook do Resend entrega o e-mail para a `core-api`, que resolve a organização pelo destinatário e dispara automaticamente o pipeline assíncrono até a geração do rascunho de cotação e do PDF.

> [!IMPORTANT]
> **Nota do ambiente de demonstração (`APP_ENV=demo`):**
> - Envie o e-mail em **texto simples, sem anexos** (o slice atual do extrator processa o corpo de texto de RFQs FCL).
> - Utilize portos presentes no snapshot de referência de demonstração: **Santos (`BRSSZ`)**, **Hamburgo (`DEHAM`)** ou **Roterdã (`NLRTM`)**.
> - Utilize o **NCM `8708.99.90`** (autopeças) e equipamentos dry FCL (**`20DV`**, **`40DV`** ou **`40HC`**).

Você pode copiar e enviar um dos dois modelos prontos abaixo:

#### Exemplo 1 (Recomendado) — Importação FCL (Roterdã → Santos | FOB)

```text
Assunto: Solicitação de cotação FCL — Importação Roterdã (NLRTM) x Santos (BRSSZ) — FOB

Olá, equipe de Pricing,

Tudo bem?

Estamos planejando uma operação de importação marítima FCL para o Brasil e gostaríamos de solicitar uma cotação detalhada de frete internacional para embarque a partir da Europa.

Abaixo, seguem todas as especificações da operação e da carga para referência:

DADOS DO EMBARQUE
Operação: Importação marítima FCL para o Brasil
Porto de origem (POL): Roterdã, Países Baixos (NLRTM)
Porto de destino (POD): Santos, Brasil (BRSSZ)
Equipamento: 2 contêineres 40HC
Incoterm: FOB Roterdã (Incoterms 2020)
Data de prontidão da carga: 2026-12-13

DADOS DA CARGA
Descrição: Peças automotivas não perigosas (carga geral seca, sem necessidade de controle de temperatura)
Peso bruto total: 18.000 kg (distribuídos nos 2 contêineres 40HC)
NCM: 8708.99.90
Valor total da mercadoria: USD 45.000,00

INFORMAÇÕES SOLICITADAS NA PROPOSTA
Para nos ajudar na análise comparativa e no planejamento de custos da importação, pedimos que a cotação traga os seguintes itens discriminados:

Cotação de frete marítimo internacional por contêiner 40HC e valor total, com eventuais sobretaxas aplicáveis devidamente detalhadas.
Taxas portuárias e taxas locais aplicáveis no destino (como THC, taxa de BL e demais encargos locais em Santos), informando a moeda de cobrança de cada item.
Prazo estimado de trânsito (transit time) entre NLRTM e BRSSZ, indicando se o serviço é direto ou com transbordo, além da frequência de saídas próxima à data de prontidão (2026-12-13).
Data de validade da tarifa ofertada e condições padrão de free time de demurrage no porto de destino.
Caso precisem de algum detalhe operacional adicional para fechar a composição de custos, podem responder por este mesmo e-mail.

Aviso importante: esta mensagem é um teste sintético de RFQ para validação em ambiente de desenvolvimento (DEV), sem embarque real.

Aguardo o retorno de vocês.

Atenciosamente,
Analista de Logística
```

#### Exemplo 2 — Exportação FCL (Santos → Hamburgo | CFR)

```text
Assunto: Solicitação de cotação FCL — Exportação Santos (BRSSZ) x Hamburgo (DEHAM) — CFR

Olá, equipe de Pricing,

Tudo bem?

Estamos programando uma operação de exportação marítima FCL a partir do Brasil e gostaríamos de solicitar uma cotação detalhada de frete internacional para entrega na Europa.

Abaixo, seguem todas as especificações da operação e da carga para referência:

DADOS DO EMBARQUE
Operação: Exportação marítima FCL a partir do Brasil
Porto de origem (POL): Santos, Brasil (BRSSZ)
Porto de destino (POD): Hamburgo, Alemanha (DEHAM)
Equipamento: 1 contêiner 20DV
Incoterm: CFR Hamburgo (Incoterms 2020)
Data de prontidão da carga: 2026-12-15

DADOS DA CARGA
Descrição: Peças automotivas não perigosas (carga geral seca, sem necessidade de controle de temperatura)
Peso bruto total: 11.200 kg (acondicionados em 1 contêiner 20DV)
NCM: 8708.99.90
Valor total da mercadoria: USD 45.000,00

INFORMAÇÕES SOLICITADAS NA PROPOSTA
Para apoiar nossa análise comparativa e o planejamento financeiro do embarque, pedimos que a cotação apresente os seguintes itens discriminados:

Cotação de frete marítimo internacional para 1 contêiner 20DV, com eventuais sobretaxas aplicáveis devidamente detalhadas.
Taxas portuárias e encargos locais aplicáveis na origem em Santos (como THC, taxa de BL, capatazia e demais despesas locais devidas no embarque), informando a moeda de cobrança de cada item.
Prazo estimado de trânsito (transit time) entre BRSSZ e DEHAM, indicando se o serviço é direto ou com transbordo, além da frequência de saídas próxima à data de prontidão (2026-12-15).
Data de validade da tarifa ofertada e condições padrão de free time de detention na origem.
Caso precisem de algum detalhe operacional adicional para fechar a composição de custos, podem responder por este mesmo e-mail.

Aviso importante: esta mensagem é um teste sintético de RFQ para validação em ambiente de desenvolvimento (DEV), sem embarque real.

Aguardo o retorno de vocês.

Atenciosamente,
Analista de Logística
```

### 3. O que validar no painel após o envio

1. **Inbox de RFQs (`/`)**: em poucos segundos o e-mail aparece na fila, percorre o pipeline (`ingestão → extração → busca de frete → precificação → renderização do PDF`) e passa a exibir status, total original e o **Equivalente em USD** (calculado pela PTAX fechamento venda).
2. **Auditoria da cotação (`/quotes/:quoteId`)**: clique na cotação para inspecionar lado a lado o e-mail original, os campos extraídos com suas citações literais (*evidence*) e nível de confiança, a composição detalhada de custos/margem/câmbio e o **preview do PDF** gerado.
3. **Ações auditadas do operador**: na tela da cotação, você pode **editar manualmente o valor de venda** (gerando registro auditável), **rejeitar** informando o motivo ou **aprovar e enviar** — ao aprovar, o sistema dispara a proposta com o PDF anexado de volta na mesma thread do e-mail recebido.
4. **Demais módulos e transparência do modo híbrido**: o painel conta ainda com `/tarifas` (tarifas net, regras de margem e identidade), `/conectores`, `/ops` e `/auto-reparo`. No build híbrido de demonstração, sessão, troca de organização, inbox, detalhe/auditoria, preview de PDF, edição, rejeição, aprovação/envio e leituras operacionais rodam **ao vivo** contra a `core-api`; as abas administrativas ainda em evolução aparecem sinalizadas como simuladas na própria interface.

## Como funciona o pipeline (S1 → S5)

```mermaid
flowchart LR
    A["E-mail RFQ<br/>(Resend + Svix)"] --> B["S1 Ingestão<br/>(R2 + tenant)"]
    B --> C["S2 Classificação &amp; Extração<br/>(AI Engine)"]
    C --> D["S3a Ofertas de Armador<br/>(Carrier / Mirror)"]
    D --> E["S3b Precificação<br/>(Go Decimal)"]
    E --> F["S4 Renderização PDF<br/>(WeasyPrint)"]
    F --> G{"Revisão Humana<br/>(Aprovar / Editar / Rejeitar)"}
    G -->|Aprovar| H["S5 Envio na Thread<br/>(Resend)"]
```

1. **S1 — Ingestão e resolução de tenant:** o webhook `/webhooks/resend` valida a assinatura Svix, identifica a organização via `resolve_inbound_org` (com quarentena auditável em `app.inbound_quarantine` para remetentes/destinatários sem correspondência) e persiste os artefatos no bucket privado do tenant.
2. **S2 — Classificação e extração auditada:** a `core-api` chama o `ai-engine` (`/v1/classify` com failover `typesafe/jev-1.14` → `perplexity/pplx-decider-flash-v1.2`, e `/v1/extract`), que extrai os campos do RFQ e executa auditoria de evidências (`perplexity/pplx-decider-v1.2`) validada deterministicamente contra referências fixadas de UN/LOCODE e NCM.
3. **S3a — Coleta de ofertas de armador:** o worker busca ofertas FCL no conector configurado (ou no conector determinístico `MIRROR` em ambiente de demonstração, marcando explicitamente `source=MIRROR` na tabela `carrier_offers`).
4. **S3b — Precificação determinística em Go:** o pacote puro `internal/pricing` aplica a matriz de Incoterms (importação e exportação), regras de markup sobre frete-base e câmbio PTAX, gerando uma versão imutável da cotação e a projeção **Equivalente em USD**.
5. **S4 e S5 — Renderização de PDF e envio na thread:** o `ai-engine` renderiza o PDF via Jinja2 + WeasyPrint (`/v1/render/quote`). Após revisão humana (aprovação, edição de venda ou rejeição auditadas), o worker `S5` envia a proposta final em resposta à thread original via Resend.

## Arquitetura e isolamento multi-tenant

O QuotePilot é multi-tenant por construção: o isolamento vive no banco de dados e na fronteira entre serviços, não apenas na interface. Veja também o diagrama completo em [docs/diagrams/quotepilot-architecture-preview.png](https://github.com/NewByteGroup/QuotePilot/blob/develop/docs/diagrams/quotepilot-architecture-preview.png).

```mermaid
flowchart TD
    WEB["apps/web<br/>(React + TS + Vite · Cloudflare Pages)<br/>Cliente gerado via OpenAPI"] -->|HTTPS + cookies HttpOnly| CORE["apps/core-api<br/>(Go · River · internal/pricing puro)"]
    CORE -->|InTenantTx + RLS| DB[("PostgreSQL 16 + pgvector<br/>ENABLE + FORCE RLS")]
    CORE -->|URLs assinadas| R2[("Cloudflare R2<br/>Prefixo por tenant")]
    CORE -->|X-Internal-Service-Key<br/>sem organization_id| AI["apps/ai-engine<br/>(Python FastAPI stateless)<br/>OpenRouter · Conectores · WeasyPrint"]
    MAIL["Resend<br/>(Inbound Svix + Outbound)"] <--> CORE
```

Invariantes arquiteturais aplicadas em todo o repositório:

- **Isolamento no PostgreSQL (RLS):** toda tabela de domínio com `organization_id` possui `ENABLE` e `FORCE ROW LEVEL SECURITY`. Toda consulta de tenant passa por `InTenantTx` (`SELECT set_config('app.current_organization_id', $1, true)`), executada pelo papel `qp_app` (`NOBYPASSRLS`), com funções `SECURITY DEFINER` travadas com `search_path = pg_catalog, pg_temp`.
- **`ai-engine` stateless e sem credenciais:** apenas a `core-api` acessa Postgres e R2. O `ai-engine` nunca possui credenciais de banco ou storage e nunca recebe `organization_id`.
- **Saída de IA não confiável por padrão:** toda resposta do `ai-engine` passa por validação de schema e limites de sanidade na `core-api` antes de ser persistida ou precificada.
- **Zero floats perto de dinheiro:** toda conta financeira usa `shopspring/decimal` (Go) e `Decimal` (Python), sem I/O dentro de `internal/pricing`.
- **Jobs River apenas com IDs:** os argumentos da fila assíncrona carregam somente identificadores, nunca conteúdo sensível de cliente ou e-mail.
- **Contratos primeiro (`contracts-drift`):** as interfaces entre `web`, `core-api` e `ai-engine` nascem em OpenAPI 3.0.3 (`packages/contracts`) e geram tipos/clientes em Go, Pydantic e TypeScript validados continuamente no CI.

## O que foi entregue neste repositório

- **`apps/core-api` (Go):** API HTTP, autenticação completa (login por senha, recuperação de senha, *magic link*, sessões JWT/cookie), webhook Resend com verificação Svix, 21 migrations `goose`, enforcement de schema e suíte real de isolamento RLS em Postgres, motor de precificação import/export FCL & AIR + equivalente em USD, pipeline River `S1 → S5`, ações auditadas de aprovação/edição/rejeição e endpoint de reprocessamento.
- **`apps/ai-engine` (Python / FastAPI):** host privado (`/v1/classify`, `/v1/extract`, `/v1/carrier-offers/search`, `/v1/render/quote`), renderizador PDF com Jinja2 + WeasyPrint, conectores (OpenRouter, BCB PTAX, Hapag-Lloyd, CMA CGM, Firecrawl e `synthetic_carrier` determinístico para testes offline) e conjunto de avaliação de extração e embeddings (`tests/eval`).
- **`apps/web` (React 19 + TypeScript + Vite):** interface em Tailwind CSS 4 + shadcn/ui com cliente gerado via `@quotepilot/contracts`, Inbox de RFQs, Auditoria de Cotação com preview de PDF, edição/rejeição/aprovação auditadas, Console de Ops e suporte a modo mock/híbrido.
- **`packages/contracts`, `infra/postgres` e CI/CD:** especificações OpenAPI 3.0.3 e JSON Schemas com codegen, scripts de verificação positiva e negativa de papéis no Postgres e pipelines completos em [.github/workflows/ci.yml](https://github.com/NewByteGroup/QuotePilot/blob/develop/.github/workflows/ci.yml) e [.github/workflows/deploy.yml](https://github.com/NewByteGroup/QuotePilot/blob/develop/.github/workflows/deploy.yml).

## Estrutura do repositório

| Caminho | Responsabilidade | Documentação |
|---|---|---|
| `apps/core-api` | Núcleo Go: API, auth, RLS, pricing determinístico e workers River | [apps/core-api/README.md](https://github.com/NewByteGroup/QuotePilot/blob/develop/apps/core-api/README.md) |
| `apps/ai-engine` | Serviço Python stateless: classificação, extração, conectores e PDF | [apps/ai-engine/README.md](https://github.com/NewByteGroup/QuotePilot/blob/develop/apps/ai-engine/README.md) |
| `apps/web` | Frontend React + TypeScript + Vite + Tailwind + shadcn/ui | [apps/web/README.md](https://github.com/NewByteGroup/QuotePilot/blob/develop/apps/web/README.md) |
| `packages/contracts` | Contratos OpenAPI 3.0.3, JSON Schemas e código gerado | [packages/contracts/README.md](https://github.com/NewByteGroup/QuotePilot/blob/develop/packages/contracts/README.md) |
| `infra/postgres` | Inicialização de roles/schemas e assertions de segurança do Postgres | [infra/README.md](https://github.com/NewByteGroup/QuotePilot/blob/develop/infra/README.md) |
| `docs/` | ADRs, RFCs, especificações técnicas, planos e diagramas | [docs/adr-rfc-plan.md](https://github.com/NewByteGroup/QuotePilot/blob/develop/docs/adr-rfc-plan.md) |

## Como executar localmente

**Pré-requisitos:** Go, Python + [`uv`](https://docs.astral.sh/uv/), Node 22 (`.nvmrc`) + `pnpm`, e Docker.

1. **Selecionar a branch `develop` e configurar variáveis de ambiente** (o arquivo `.env.example` lista apenas nomes):

   ```sh
   git switch develop
   cp .env.example .env
   ```

2. **Subir o PostgreSQL local (`pgvector:0.8.2-pg16`) e validar roles/privilégios:**

   ```sh
   make db-up
   make db-check
   make db-check-negative
   ```

3. **Rodar testes e paridade local com o CI:**

   ```sh
   make test              # Testes unitários de core-api, ai-engine e web
   make test-integration  # Migrations + suíte real de isolamento RLS em Postgres
   make ci                # Lint, testes, checks de banco, integração e contracts-drift
   ```

4. **Subir apenas o frontend em modo mock (MSW, sem precisar de backend):**

   ```sh
   pnpm install
   cd apps/web && pnpm dev
   ```

Para detalhes de variáveis de ambiente, modo híbrido ou execução individual de cada serviço, consulte [apps/core-api/README.md](https://github.com/NewByteGroup/QuotePilot/blob/develop/apps/core-api/README.md), [apps/ai-engine/README.md](https://github.com/NewByteGroup/QuotePilot/blob/develop/apps/ai-engine/README.md) e [apps/web/README.md](https://github.com/NewByteGroup/QuotePilot/blob/develop/apps/web/README.md).

## Escopo do MVP v1.3 e Piloto

- **Escopo v1.3:** cotações de importação e exportação nos modais **FCL** e **AIR** para os custos devidos pelo solicitante segundo o Incoterm (LCL, Door-to-Door e AFRMM estão fora do escopo desta etapa).
- **Piloto:** conduzido com 4 empresas de comércio exterior operando pelos portos e aeroportos de Santos, Itajaí, Paranaguá, GRU e Viracopos, com as metas:
  - menos de 5 minutos da chegada do e-mail à proposta pronta para aprovação (vs. 24–48 h no fluxo manual);
  - 100% do cálculo auditável linha a linha;
  - zero vazamento entre tenants em qualquer caminho de consulta.

## Time NewByte

| Pessoa | Papel |
|---|---|
| **Marcelo** | Product Owner, arquitetura de agentes de IA e UI/UX |
| **Pedro** | Tech Lead de backend, multi-tenancy e motor de precificação |
| **Amanda** | Frontend, automação e operações |

## Documentação e Licença

- Decisões arquiteturais (ADR-001 a ADR-008), RFCs e especificações estão indexadas em [docs/adr-rfc-plan.md](https://github.com/NewByteGroup/QuotePilot/blob/develop/docs/adr-rfc-plan.md).
- Licença: **Apache License 2.0** — veja [LICENSE](LICENSE).

---

<div align="center">

**NewByte** · Hack Brasil 2026 · [contato@quotepilot.com.br](mailto:contato@quotepilot.com.br)

</div>
