# AlwaysDevOPS

Lê os logs de produção de um projecto, faz a triagem e envia por e-mail o que há para fazer. Cada problema vem num bloco **pronto a colar numa sessão do Claude**, onde se investiga e corrige à mão.

Não tem IA, não mexe no código nem no servidor e não lê segredos. Só lê logs, corre umas sondas e envia e-mails. É um binário Go só com a biblioteca padrão, e cada projecto é uma instância `alwaysdevops@<nome>` com a sua config.

## O que vê

| Fonte | Formato | O que tira |
|---|---|---|
| journald (`unit`) | `golog` | Linhas do `log` do Go com tag (`[isup]`, `r2-put:`); panics com stack (juntam-se as linhas); `[Recovery]` do gin; `SLOW SQL` e `ERROR:` do GORM; `[GIN]` 5xx e pedidos lentos; reinícios, OOM e saídas do systemd |
| ficheiro | `nginx_error` | `connect() failed`, `upstream timed out`… (contam para «backend não responde») |
| ficheiro | `nginx_access` | 5xx, 502/504 e pedidos lentos (com `$request_time` no fim do `log_format`) |
| ficheiro | `postgres` | `ERROR` / `FATAL` / `PANIC`, com as linhas `DETAIL` e `STATEMENT` juntas |
| ficheiro | `plain` | Qualquer linha com palavras de erro |

Sondas: `http` (health, versão em produção), `disk`, `tls` (dias até expirar) e `logfile` (um cron como o do backup: a última linha boa tem de vir depois do último erro e o ficheiro tem de ser recente).

## Triagem

1. Cada linha vira um **molde**, sem IDs, números, IPs, e-mails nem durações. O molde dá uma **impressão digital** de 8 caracteres. Os caminhos de compilação passam a caminhos do repositório (`repo.markers`), por isso o mesmo erro compilado em worktrees diferentes conta como um só.
2. Política por tipo (`policy` na config):
   - **p1**: e-mail em ~15 s, com o contexto à volta. Por omissão: panic, OOM e Postgres FATAL.
   - **p2**: resumo de hora a hora, só se for **novo**, **voltou**, deu um **pico** (5× a média dos últimos 7 dias, mínimo 10) ou está **a subir** (10× desde o último aviso). Por omissão: erros, 5xx e sondas.
   - **daily**: só no relatório diário. Por omissão: SQL lento, pedidos lentos, upstream e saídas do processo.
   - **ignore**.
3. **Incidentes P1**, com um e-mail ao abrir e outro ao fechar:
   - o health falha 3 vezes seguidas;
   - 3 reinícios em 10 min;
   - 5 respostas 502/504 ou ligações recusadas num minuto;
   - disco abaixo do mínimo;
   - certificado a menos de 3 dias de expirar.
4. **Anti-spam:** a mesma impressão digital só volta a mandar e-mail passadas 6 h, a não ser que a contagem suba 10×.
5. **Relatório diário** (`daily_at`, hora local): estado, versão, pedidos HTTP, sondas em falha, incidentes, resolvidos e os mais frequentes. É sempre enviado: **se não chegar, o AlwaysDevOPS está em baixo.**
6. **Primeiro arranque:** lê 7 dias de histórico em silêncio e envia **um** «Inventário inicial» com o que já lá estava. Daí para a frente só avisa do que for novo.

Antes de guardar ou enviar, o texto é limpo: e-mails, telefones, IPs, tokens, JWT, cabeçalhos `Authorization`/`Cookie`, palavras-passe em URLs e valores de SQL (`VALUES (…)`, `'…'`).

## Usar

```bash
go test ./...
go build -o alwaysdevops ./cmd/alwaysdevops
```

```bash
# o que teria enviado nos últimos 7 dias (lê os logs, não envia nada)
alwaysdevops replay -config examples/mavonela.json -since 7d -warmup 2d -out ./replay

alwaysdevops check      -config x.json   # valida a config e corre cada sonda uma vez
alwaysdevops test-email -config x.json   # envia um e-mail de teste
alwaysdevops status     -config x.json   # impressões digitais, sondas e incidentes do estado
```

O replay tem de correr no servidor, onde estão os logs. Para isso, copia-se o binário com `GOOS=linux` para `/tmp`.

## Instalar num servidor

```bash
deploy/install.sh testlake examples/mavonela.json --to eu@exemplo.com --smtp-from /opt/mavonela/secrets/mavonela.env
deploy/install.sh testlake examples/mavonela.json --start
```

O script compila e copia, cria o utilizador `alwaysdevops` (grupos `systemd-journal` e `adm`) e instala:
- `/etc/alwaysdevops/<nome>.json`, a config;
- `/etc/alwaysdevops/<nome>.env`, com `SMTP_*` e `ALWAYSDEVOPS_TO`, que **não vai para o git**;
- `alwaysdevops@.service`.

Sem `--start` só instala e corre o `check`. O estado fica em `/var/lib/alwaysdevops/<nome>`.

- Silenciar um problema: em `ignore`, acrescente `{"fingerprint": "ab12cd34", "why": "…"}` e corra `systemctl reload alwaysdevops@<nome>`.
- Ver o que está a fazer: `journalctl -u alwaysdevops@<nome> -f`.

## Limites

- Corre no mesmo servidor que vigia: se o servidor cair, não consegue avisar. Para isso use uma verificação externa (UptimeRobot, Better Stack, healthchecks.io) ao `/health` público.
- Se o SMTP falhar, os e-mails ficam em `<state>/spool` e são reenviados a cada minuto durante 3 dias.
