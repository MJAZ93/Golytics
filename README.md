# Golytics

Lê os logs de produção de um projecto, faz a triagem e envia por e-mail o que há para fazer. Cada problema vem num bloco **pronto a colar numa sessão do Claude**, onde se investiga e corrige à mão. Acompanha cada problema até estar corrigido: diz «corrigido na versão X» quando o erro deixa de aparecer depois de um deploy, e avisa logo se ele voltar.

Não tem IA, não mexe no código nem no servidor e não lê segredos. Só lê logs, corre umas sondas e envia e-mails.

## Instalar num projecto novo

No Mac, uma vez:

```bash
git clone git@github.com:MJAZ93/Golytics.git && cd Golytics && make install
```

Depois, para cada servidor (qualquer alias do `~/.ssh/config`):

```bash
golytics install edm
```

O comando copia o binário por SSH e abre o assistente no servidor. O assistente deteta sozinho:
- o serviço systemd da aplicação e o formato dos logs (Go ou texto);
- as portas e o endpoint de health (e a versão que ele devolve);
- os sites nginx que apontam para a aplicação, os domínios e o certificado;
- a base Postgres, a partir das variáveis da aplicação;
- o cron com log (backups);
- a pasta do código nos caminhos dos logs;
- o SMTP da aplicação, se existir.

Só tens de confirmar o que vigiar e escrever o e-mail. No fim envia um e-mail de teste e, pouco depois, o «Inventário inicial» com o que já está nos logs.

### Ou directamente no servidor

Na pasta onde vive a aplicação:

```bash
cd /opt/a-minha-app && curl -fsSL https://raw.githubusercontent.com/MJAZ93/Golytics/main/install.sh | sh
```

Descarrega o binário da última release e abre o mesmo assistente, já com o serviço que corre nessa pasta escolhido. Para só actualizar: `… | sh -s -- --update`. Enquanto o repositório for privado, o servidor precisa de um `GITHUB_TOKEN=…` com leitura do repositório (ou do `gh` com login).

Correr outra vez no mesmo servidor serve para acrescentar outro projecto, reconfigurar um que já lá está ou só atualizar o binário e reiniciar tudo.

## Usar no dia a dia

O mais fácil é escrever só `golytics`:
- **No Mac**, abre o menu dos teus servidores (os que instalaste). Daí entras num servidor, instalas noutro ou actualizas todos de uma vez.
- **No servidor**, abre o menu dos projectos: problemas e acompanhamento, abrir um problema (marcar corrigido, nota, reabrir, silenciar, bloco para o Claude), logs ao vivo, sondas e e-mail de teste. Em listas compridas, `/` procura.

Os mesmos comandos existem soltos, para scripts e para quem prefere escrever.
Do Mac (`golytics on SERVIDOR …`) ou no servidor (`golytics …`):

```
golytics ls                      projectos no servidor, quantos em aberto, quantos voltaram
golytics status [PROJ]           problemas por estado: voltaram · em aberto · à espera · corrigidos
golytics show [PROJ] ID          histórico de um problema e o bloco para o Claude
golytics fixed [PROJ] ID "nota"  marcar como corrigido: confirma depois do próximo deploy
golytics reopen [PROJ] ID        reabrir
golytics silence [PROJ] ID "por" deixar de avisar (ruído)
golytics logs [PROJ]             o que o serviço está a fazer
golytics test-email [PROJ]       e-mail de teste
```

Exemplo: `golytics on testlake status` ou `golytics on edm show 52cbdcae`.

## Acompanhamento

Cada problema (uma «impressão digital») tem um estado, guardado em SQLite (`/var/lib/golytics/<proj>/golytics.db`):

| Estado | Quando |
|---|---|
| **em aberto** | Está a acontecer |
| **à espera de confirmar** | Houve um deploy (a versão do health mudou) e o erro não voltou, ou foi marcado com `fixed` e o deploy já aconteceu |
| **corrigido** | Ficou fora durante 3 vezes o seu intervalo habitual (entre 6 h e 7 dias; 48 h para erros raros). Vem um e-mail «✓ corrigido na versão X» |
| **voltou** | Apareceu depois de corrigido: **e-mail na hora**, com a versão em que voltou |
| **parou sozinho** | Deixou de aparecer sem deploy nem marcação (fica no relatório diário) |

O relatório diário traz a secção «Acompanhamento»: em aberto, à espera, corrigidos nas últimas 24 h e os que voltaram. Cada problema tem um histórico (apareceu, avisado, deploy, marcado, corrigido, voltou), que se vê com `show`.

## Triagem

1. Cada linha vira um **molde**, sem IDs, números, IPs, e-mails nem durações, e o molde dá uma **impressão digital** de 8 caracteres. Os caminhos de compilação passam a caminhos do repositório, por isso o mesmo erro compilado em worktrees diferentes conta como um só.
2. O que cada tipo de problema faz:
   - **p1** (e-mail em ~15 s, com o contexto à volta): panic, OOM, Postgres FATAL e os que voltaram depois de corrigidos.
   - **p2** (resumo de hora a hora): erros e 5xx, só se forem novos, se voltaram, se deram um pico (5× a média de 7 dias) ou se estão a subir.
   - **daily** (só no relatório diário): SQL lento, pedidos lentos, upstream.
3. **Incidentes P1**, com um e-mail ao abrir e outro ao fechar: o health falha 3 vezes seguidas, 3 reinícios em 10 min, 5 respostas 502/504 num minuto, disco abaixo do mínimo ou certificado a menos de 3 dias de expirar.
   Quando o serviço reinicia em ciclo, o e-mail começa por um **veredicto** («Causa provável: … · Confiança: … · Próximo passo: …»). O Golytics classifica a morte pelas linhas do systemd (exit≠0, panic, OOM, SIGKILL por timeout de paragem, SIGTERM, kill externo) e junta a evidência que leu no servidor na altura, só com leituras: o OOM no log do kernel, o `systemctl show` e o `memory.events` da unit, os `sudo systemctl/kill` dessa janela e o binário que corria (tamanho, data, sha256). As linhas antes da morte vêm sem os pedidos 2xx e sem o «record not found» do GORM. Para ver o mesmo à mão: `golytics evidence UNIT [HORAS]`.
4. **Relatório diário** à hora escolhida. Chega sempre: se não chegar, o Golytics está em baixo.
5. Antes de guardar ou enviar, o texto é limpo: e-mails, telefones, IPs, tokens, JWT, cabeçalhos `Authorization`/`Cookie` e valores de SQL.

## No servidor

- Serviço `golytics@<proj>`, com o utilizador `golytics` (grupos `systemd-journal` e `adm`), sistema de ficheiros só de leitura, 256 MB e 50% de CPU no máximo.
- `/etc/golytics/<proj>.json` é a config (pode viver num repositório) e `/etc/golytics/<proj>.env` tem o SMTP e os destinatários.
- Se o SMTP falhar, os e-mails ficam em `<estado>/spool` e são reenviados durante 3 dias.

Uma instalação antiga com o nome AlwaysDevOPS passa sozinha para Golytics no próximo `install … --update`, com a config, o estado e o histórico.

## Desenvolver

```bash
make test                     # go vet + testes
make install                  # binário do Mac com os servidores Linux (amd64 e arm64) lá dentro
make release TAG=v0.2.0       # publica os binários Linux numa release (para o install.sh)
golytics replay -config x.json -since 7d -warmup 2d -out ./replay   # no servidor: o que teria enviado
```

## Limites

- Corre no mesmo servidor que vigia: se o servidor cair, não consegue avisar. Para isso, usa uma verificação externa (UptimeRobot, Better Stack, healthchecks.io) ao `/health` público.
- O «corrigido» depende de o health devolver a versão. Sem isso, só existe «parou sozinho» e o que marcares com `fixed`.
