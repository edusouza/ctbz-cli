package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/edusouza/ctbz-cli/internal/api"
	"github.com/edusouza/ctbz-cli/internal/ctbz"
	"github.com/edusouza/ctbz-cli/internal/output"
)

// errosImportacao traduz os erros de negócio do upload de extrato (identificador → mensagem).
var errosImportacao = map[string]string{
	"exception/movimentacao-financeira-901": "por enquanto a importação deste banco aceita só OFX",
	"exception/movimentacao-financeira-902": "o extrato não corresponde ao banco da conta escolhida",
	"exception/movimentacao-financeira-903": "o extrato não corresponde à conta escolhida",
	"exception/movimentacao-financeira-904": "o extrato não corresponde à agência e à conta escolhidas",
	"exception/movimentacao-financeira-905": "o extrato não corresponde à agência escolhida",
}

// traduzErroImportacao torna os erros conhecidos do upload acionáveis.
func traduzErroImportacao(err error) error {
	var we *ctbz.WriteError
	if !errors.As(err, &we) {
		return err
	}
	if msg, ok := errosImportacao[we.Identificador]; ok {
		return fmt.Errorf("%s (%s)", msg, we.Message)
	}
	switch {
	case strings.Contains(we.Message, "CONTA-NAO-CADASTRADA"):
		return errors.New("a conta bancária do extrato não está cadastrada; cadastre-a com ctbz contas-bancarias adicionar e importe de novo")
	case strings.Contains(we.Message, "ERRO-NA-VALIDACAO-DE-DOCUMENTO-API-CONTABIL"):
		return errors.New("a Contabilizei não reconheceu o arquivo como extrato bancário; tente o OFX do banco ou o PDF " +
			"baixado direto do internet banking e, se continuar, abra um chamado no painel")
	}
	return err
}

// validarArquivoExtrato confere a extensão e o tamanho e devolve o formato (a extensão em
// maiúsculas: OFX, PDF, CSV…). Se o banco aceita o formato, quem diz é validarContaUpload.
func validarArquivoExtrato(caminho string) (string, os.FileInfo, error) {
	ext := strings.ToUpper(strings.TrimPrefix(filepath.Ext(caminho), "."))
	if ext == "" {
		return "", nil, usageError{fmt.Errorf("o arquivo do extrato não tem extensão (.ofx, .pdf, .csv…): %s", caminho)}
	}
	fi, err := os.Stat(caminho)
	if err != nil {
		return "", nil, usageError{fmt.Errorf("lendo o arquivo: %w", err)}
	}
	if fi.Size() > api.TamanhoMaximoExtrato {
		return "", nil, usageError{fmt.Errorf("o arquivo tem %d MB; o limite é 30 MB", fi.Size()>>20)}
	}
	return ext, fi, nil
}

func newExtratosImportarCmd() *cobra.Command {
	var saldoFinal string
	var substituir bool
	cmd := &cobra.Command{
		Use:   "importar ARQUIVO",
		Short: "Importa o extrato bancário (OFX, PDF ou o formato que o banco aceita) de uma conta num mês",
		Long: `Importa o extrato do mês de uma conta bancária, como a tela "Importar extrato" do painel
(risco médio: entra na contabilidade; desfaça com ctbz extratos excluir).

Antes de enviar, a CLI confere o tamanho (até 30 MB), se o banco aceita o formato do arquivo
(a lista vem da Contabilizei, e a mensagem de erro a mostra; OFX fora da lista passa com um
aviso, porque o painel o importa assim mesmo, como no Inter), se a conta é integrada (essas
não precisam de importação), se há um período anterior pendente e se a competência já foi
importada ou está em processamento: recusa IMPORTADO (o painel não mostra "Importar" nesse
caso) e PROCESSANDO.

A exceção é PROCESSANDO com o botão "Importar" do painel e sem nenhum lançamento: é como a
competência fica depois de excluir o extrato, até um novo arquivo entrar, e aí a CLI importa,
como o painel. O mesmo par (PROCESSANDO com o botão) aparece nos minutos em que a Contabilizei
processa um extrato recém-importado; por isso a CLI só importa se extrato/info confirma zero
lançamentos e se o registro de ações (ctbz acoes) não tem uma importação desta conta concluída
há menos de 30 minutos. Senão, recusa e manda conferir com ctbz extratos.
CSV, XLS e os outros formatos de importação manual também são recusados sobre um extrato
importado, para a importação manual não duplicar os lançamentos, e não aceitam --substituir.
OFX fora da lista do banco também não aceita --substituir (código 2, nada enviado): a exclusão
do extrato atual vem antes do envio, que a Contabilizei pode recusar; exclua antes com
ctbz extratos excluir e importe sem --substituir.

OFX e PDF passam pela tela "Importar extrato":

  1. envia o arquivo;
  2. no OFX, lê o saldo do último dia que a Contabilizei encontrou e pede para confirmar
     (--yes aceita o lido). Com --saldo-final igual ao lido, segue. Se a Contabilizei não leu
     saldo ou leu R$ 0,00 (visto com um OFX do Banco Inter que tinha saldo), vai o da flag,
     com um aviso. Lido diferente e não zero: no terminal, sem --yes, a CLI mostra os dois e
     pergunta se vai o da flag; com --yes ou sem terminal, a importação para;
  3. conclui a importação.

O resultado traz saldo_ultimo_dia (o enviado), saldo_lido (o que a Contabilizei leu, nulo se
não leu) e saldo_divergente (verdadeiro quando foi o de --saldo-final no lugar de um lido
diferente ou ausente). Com --substituir, o saldo lido só é conhecido depois da exclusão: se
ele divergir e a importação parar, o extrato antigo já foi excluído. Por isso, com --substituir e
--saldo-final, a CLI antes confere o saldo (LEDGERBAL) do próprio OFX: se ele for diferente de
--saldo-final, recusa (código 2) sem excluir nem enviar nada. A confirmação sempre avisa que a
exclusão vem antes do envio e que, se o arquivo ou o saldo forem recusados, o mês fica sem
extrato (e, com lançamentos, sem as classificações).

Os demais formatos que o banco aceita (CSV, XLS…) vão pela Central de Documentos, como no
painel: um envio só, sem conclusão nem saldo, e a Contabilizei importa o arquivo manualmente,
em até 45 dias. O resultado sai com situacao "enviado" e importacao "manual". Até a importação,
a competência continua PENDENTE em ctbz extratos, o que é o esperado: não envie o arquivo de
novo; acompanhe na Central de Documentos do painel.

Ao final, a CLI relê a competência: em processamento, avisa para conferir depois e não
importar de novo (o botão "Importar" do painel pode continuar visível enquanto isso);
importada sem nenhum lançamento, avisa no stderr.

Para refazer a importação de um mês já importado (ex.: um extrato vazio criado pelo
processamento de outro mês, ou o arquivo errado), use --substituir: a CLI exclui o extrato
atual e importa o arquivo, com uma confirmação só, como excluir e importar no painel. Se o
extrato atual tem lançamentos, o risco é alto (as classificações se perdem; digite
"confirmo"); se está vazio, é médio. Se os contadores já concluíram a classificação, o painel
não deixa excluir, e a CLI também não. Se a exclusão der certo e a importação falhar, a CLI
relê a competência e diz em que situação ela ficou: pendente ou PROCESSANDO com o botão
"Importar" do painel, corrija e rode o comando de novo, sem --substituir; PROCESSANDO sem o
botão, espere e confira com ctbz extratos antes de importar de novo. Se a conexão cair ou o
servidor responder com erro 5xx ao concluir, não se sabe se o novo arquivo entrou: confira
antes de qualquer nova tentativa, e não use --substituir, que excluiria o extrato novo.

Se a importação parar depois do envio (saldo recusado, extrato de outra competência), o
arquivo fica enviado mas o extrato não é efetivado; corrija e rode o comando de novo.

Se a conexão cair ou o servidor responder com erro 5xx (502, 504…) no envio do arquivo, a CLI
relê a situação do extrato: se a competência continua pendente (ou não aparece), nada foi
efetivado e é seguro rodar o mesmo comando de novo (o arquivo vai com o mesmo nome e substitui
o anterior). Se isso acontecer ao concluir a importação, ou se a competência aparecer em
qualquer outra situação (IMPORTADO, PROCESSANDO com ou sem o botão "Importar"…), a importação
pode ter sido aplicada: confira com ctbz extratos e ctbz extratos lancamentos antes de
repetir, para não importar duas vezes.

Pede confirmação (--yes em scripts) e aceita --dry-run, que mostra o envio e a conclusão sem
enviar nada.`,
		Example: `  ctbz extratos importar extrato-setembro.ofx --conta-bancaria 1000000000000001 --competencia 2026-09
  ctbz extratos importar extrato.ofx --conta-bancaria 1000000000000001 --competencia 2026-09 \
    --saldo-final 1.234,56 --yes
  ctbz extratos importar extrato-setembro.pdf --conta-bancaria 1000000000000001 --competencia 2026-09 \
    --substituir --dry-run
  ctbz extratos importar extrato-setembro.csv --conta-bancaria 1000000000000001 --competencia 2026-09`,
		Args: exactArgs(1, "o ARQUIVO do extrato"),
		RunE: func(cmd *cobra.Command, args []string) error {
			alvo, err := extratoFlags(cmd)
			if err != nil {
				return err
			}
			formatoArq, fi, err := validarArquivoExtrato(args[0])
			if err != nil {
				return err
			}
			var saldoEsperado *int64
			if saldoFinal != "" {
				if formatoArq != "OFX" {
					return usageError{errors.New("--saldo-final só vale para extratos OFX")}
				}
				c, err := parseValor(saldoFinal)
				if err != nil {
					return usageError{err}
				}
				saldoEsperado = &c
			}
			f, err := outputFormat(cmd, "")
			if err != nil {
				return err
			}
			s := streamsOf(cmd)
			ctx := cmd.Context()
			g := sessionGetter{s}
			ini, err := api.BuscarUploadExtratoInit(ctx, g)
			if err != nil {
				return err
			}
			aviso, err := validarContaUpload(ini, alvo.conta, formatoArq)
			if err != nil {
				return err
			}
			if aviso != "" {
				fmt.Fprintln(s.err, aviso)
			}
			per, err := api.BuscarPermiteImportacao(ctx, g, alvo.conta, alvo.ano(), alvo.mesNum())
			if err != nil {
				return err
			}
			if err := periodoLiberado(per, alvo); err != nil {
				return err
			}
			// CSV, XLS e outros formatos fora da tela "Importar extrato" vão pela Central de
			// Documentos, num envio só, e a Contabilizei os importa manualmente (#899).
			manual := !api.ImportacaoAutomatica(formatoArq)
			existente, aguardando, err := competenciaImportavel(ctx, s, g, alvo, substituir, manual)
			if err != nil {
				return err
			}
			if existente != nil && aviso != "" {
				// A exclusão vem antes do envio, e o aviso admite que a Contabilizei pode recusar o
				// arquivo: não se arrisca o extrato e as classificações por um envio incerto (#1016).
				return usageError{fmt.Errorf("--substituir não vale para este arquivo: o banco desta conta não lista OFX entre os formatos aceitos, " +
					"a Contabilizei pode recusar o envio, e a exclusão do extrato atual (com as classificações) vem antes. " +
					"Se quer arriscar, exclua antes com `ctbz extratos excluir` e importe o OFX sem --substituir, em dois passos, " +
					"ou use um formato que o banco liste")}
			}
			lista, err := api.BuscarContasBancarias(ctx, g)
			if err != nil {
				return err
			}
			numeroConta, descConta := "", ""
			for _, cb := range lista.ContasBancarias {
				if cb.ID == alvo.conta {
					numeroConta = normalizarConta(cb.ContaCorrente)
					descConta = descreverConta(semControle(cb.NomeBanco), semControle(cb.Agencia), semControle(cb.ContaCorrente))
				}
			}
			if numeroConta == "" {
				return fmt.Errorf("conta bancária %d não encontrada; veja ctbz contas-bancarias", alvo.conta)
			}
			conteudo, err := os.ReadFile(args[0])
			if err != nil {
				return err
			}
			if existente != nil && formatoArq == "OFX" && saldoEsperado != nil {
				// A divergência com o saldo lido pela Contabilizei só aparece depois do DELETE: o que o
				// próprio arquivo diz dá para conferir antes, sem perder nada (#880).
				if local, ok := saldoLocalOFX(conteudo); ok && local != 0 && local != *saldoEsperado {
					return usageError{fmt.Errorf("o saldo do arquivo (%s) é diferente de --saldo-final (%s); nada foi excluído nem enviado. "+
						"Confira o --saldo-final ou, se o certo é ele, exclua antes com `ctbz extratos excluir` e importe sem --substituir",
						formatarCentavos(local), formatarCentavos(*saldoEsperado))}
				}
			}
			store, err := ctbz.DefaultStore()
			if err != nil {
				return err
			}
			sess, err := store.LoadSession()
			if err != nil {
				return err
			}
			cnpj := currentCNPJ(sess)
			nome := api.NomeArquivoExtrato(cnpj, alvo.ano(), alvo.mesNum(), numeroConta, fi.ModTime().UnixMilli(), formatoArq)
			arquivo := api.ArquivoExtrato{NomeArquivo: nome, Ano: alvo.ano(), Mes: alvo.mesNum(), IDConta: alvo.conta,
				Arquivo: filepath.Base(args[0]), Conteudo: conteudo}
			yes, _ := cmd.Flags().GetBool("yes")
			mes := alvo.mes.Format("01/2006")
			viaCentral := ""
			if manual {
				viaCentral = " pela Central de Documentos"
			}
			op := operacao{Risco: riscoMedio, ID: fmt.Sprint(alvo.conta), Resumo: fmt.Sprintf("Importar o extrato %s (%s, %s) da conta %d em %s%s",
				arquivo.Arquivo, formatoArq, tamanhoArquivo(len(conteudo)), alvo.conta, mes, viaCentral)}
			if existente != nil {
				atual := "quantidade de lançamentos desconhecida"
				if existente.lancamentos != nil {
					atual = fmt.Sprintf("%d lançamentos", *existente.lancamentos)
				}
				op.Resumo = fmt.Sprintf("Substituir o extrato de %s da conta %d (%s) (atual: %s) pelo arquivo %s (%s, %s)",
					mes, alvo.conta, descConta, atual, arquivo.Arquivo, formatoArq, tamanhoArquivo(len(conteudo)))
				// Excluir um extrato vazio não perde nada; com lançamentos, perde as classificações.
				if !existente.vazio() {
					op.Risco = riscoAlto
					op.Consequencia = "O extrato atual é excluído antes do envio: as classificações e informações adicionais das movimentações se perdem e não dá para desfazer."
				}
			}
			if saldoEsperado != nil {
				op.Resumo += fmt.Sprintf(", com saldo do último dia %s (--saldo-final)", formatarCentavos(*saldoEsperado))
				if existente != nil {
					op.Consequencia += " O saldo lido pela Contabilizei só é conhecido depois da exclusão: se ele for diferente de --saldo-final e " +
						"não zero, a importação para com o extrato atual já excluído."
				}
			}
			if existente != nil {
				// Uma confirmação cobre duas escritas: a exclusão não espera o novo arquivo ser aceito (#880).
				// Vai no resumo, que aparece em qualquer risco, com --yes e no --dry-run.
				op.Resumo += "; a exclusão vem antes do envio: se a Contabilizei recusar o arquivo ou o saldo não for confirmado, " +
					"o mês fica sem extrato até um novo arquivo entrar"
			}
			if aguardando {
				// O resumo é o que a confirmação sempre mostra, inclusive com --yes.
				op.Resumo += "; a competência está PROCESSANDO com o botão \"Importar\" do painel e sem lançamentos, como fica depois de " +
					"excluir o extrato (se este mês acabou de ser importado, não confirme)"
			}
			var saldo *saldoEnviado
			// importarArquivo envia o arquivo, confirma o saldo (OFX) e conclui a importação.
			importarArquivo := func(snd api.Sender) error {
				if manual {
					return enviarPelaCentral(ctx, snd, api.ExtratoDocumentos{Ano: alvo.ano(), Mes: alvo.mesNum(), IDContaBancaria: alvo.conta,
						Arquivo: arquivo.Arquivo, Conteudo: conteudo})
				}
				if err := api.EnviarExtrato(ctx, snd, arquivo); err != nil {
					if falha, causa, ok := envioIncerto(err); ok {
						return orientarEnvioIncerto(ctx, g, alvo, falha, causa)
					}
					return traduzErroImportacao(err)
				}
				evento := api.EventoUploadExtrato{Ano: alvo.ano(), Mes: alvo.mesNum(), CNPJ: cnpj, IDContaBancaria: alvo.conta, NomeArquivoStorage: nome}
				if formatoArq == "OFX" {
					sal, err := saldoConfirmado(ctx, snd, s, g, alvo, nome, saldoEsperado, yes)
					if err != nil {
						return err
					}
					saldo = &sal
					evento.Respostas = []api.RespostaSaldo{{Tipo: "SALDO_ULTIMO_MES", Data: now().UTC().Format("2006-01-02T15:04:05.000Z"), Valor: sal.valor}}
				}
				if err := api.ConcluirImportacaoExtrato(ctx, snd, evento); err != nil {
					if falha, causa, ok := envioIncerto(err); ok {
						return &importacaoIncerta{fmt.Errorf("o arquivo foi enviado, mas %s ao concluir a importação, que pode ou não ter sido aplicada; confira com %s antes de repetir: %w",
							falha, comandoConferirExtrato(alvo), causa)}
					}
					return fmt.Errorf("o arquivo foi enviado, mas a importação não foi concluída: %w", err)
				}
				return nil
			}
			if manual {
				// O envio manual não muda a situação da competência: nada barra um reenvio (#921).
				fmt.Fprintln(s.err, "Envio para importação manual: até a Contabilizei importar o arquivo, a competência continua "+
					"PENDENTE em `ctbz extratos`. Se você já enviou este extrato, não envie de novo: confira na Central de Documentos do painel.")
			}
			enviado, err := escrever(cmd, op, func(snd api.Sender) error {
				if existente != nil {
					if err := api.ExcluirExtrato(ctx, snd, alvo.conta, alvo.ano(), alvo.mesNum()); err != nil {
						return fmt.Errorf("excluindo o extrato atual de %s (o novo arquivo não foi enviado): %w", mes, err)
					}
				}
				err := importarArquivo(snd)
				var incerta *importacaoIncerta
				switch {
				case err == nil || existente == nil:
					return err
				case errors.As(err, &incerta):
					return fmt.Errorf("o extrato antigo de %s foi excluído e não se sabe se o novo arquivo foi importado "+
						"(não use --substituir antes de conferir: ele excluiria o extrato novo): %w", mes, err)
				}
				return falhaDepoisDeExcluir(ctx, g, alvo, err)
			})
			if err != nil || !enviado {
				return err
			}
			situacao, importacao, arquivoEnviado := "importado", "automatica", nome
			if manual {
				situacao, importacao, arquivoEnviado = "enviado", "manual", arquivo.Arquivo
				fmt.Fprintf(s.err, "O formato não é OFX nem PDF: a Contabilizei importa este extrato manualmente, em até 45 dias. "+
					"Até lá a competência continua PENDENTE em `ctbz extratos`, o que é o esperado: não envie o arquivo de novo; "+
					"acompanhe na Central de Documentos do painel.\n")
			}
			var situacaoExtrato, quantidade any
			if sit, err := situacaoExtratoAlvo(ctx, g, alvo); err != nil {
				fmt.Fprintf(s.err, "aviso: extrato %s, mas não foi possível reler os extratos: %v\n", situacao, err)
			} else {
				situacaoExtrato = nilIfEmpty(sit)
				if !manual {
					quantidade = conferirImportado(ctx, s, g, alvo, sit)
				}
			}
			rec := resultadoEscrita("importar", situacao, alvo.conta).
				Add("competencia", "Competência", mes).
				Add("importacao", "Importação", importacao).
				Add("arquivo", "Arquivo", arquivoEnviado).
				Add("saldo_ultimo_dia", "Saldo do último dia", moneyOrNil(saldoValor(saldo))).
				Add("saldo_lido", "Saldo lido pela Contabilizei", moneyOrNil(saldoLido(saldo))).
				Add("saldo_divergente", "Saldo de --saldo-final no lugar do lido", saldo != nil && saldo.divergente).
				Add("situacao_extrato", "Situação do extrato", situacaoExtrato).
				Add("quantidade_lancamentos", "Lançamentos", quantidade).
				Add("substituiu_extrato", "Substituiu o extrato anterior", existente != nil)
			return output.Write(s.out, f, rec)
		},
	}
	addContaBancariaFlag(cmd)
	addCompetenciaFlag(cmd)
	cmd.Flags().StringVar(&saldoFinal, "saldo-final", "", "saldo do último dia (OFX): vai no lugar de um saldo lido zero ou ausente; diferente de um lido não zero, a importação para (no terminal, pergunta)")
	cmd.Flags().BoolVar(&substituir, "substituir", false, "se o extrato do mês já foi importado, exclui-o antes e importa este arquivo (como excluir e importar no painel)")
	addWriteFlags(cmd)
	return cmd
}

// extratoDoAlvo relê o extrato da conta na competência (nil se não aparece).
func extratoDoAlvo(ctx context.Context, g api.Getter, alvo extratoAlvo) (*api.Extrato, error) {
	es, err := api.BuscarExtratos(ctx, g)
	if err != nil {
		return nil, err
	}
	for i, e := range es {
		if e.IDContaBancaria == alvo.conta && e.Ano == alvo.ano() && e.Mes == alvo.mesNum() {
			return &es[i], nil
		}
	}
	return nil, nil
}

// situacaoDe é a situação do extrato ("" se ele não aparece).
func situacaoDe(e *api.Extrato) string {
	if e == nil {
		return ""
	}
	return e.Situacao
}

// situacaoExtratoAlvo relê a situação do extrato da conta na competência ("" se não aparece).
func situacaoExtratoAlvo(ctx context.Context, g api.Getter, alvo extratoAlvo) (string, error) {
	e, err := extratoDoAlvo(ctx, g, alvo)
	return situacaoDe(e), err
}

// extratoExistente é o extrato já importado que --substituir exclui antes de importar.
type extratoExistente struct {
	lancamentos *int // nil quando extrato/info não traz a quantidade
}

// vazio diz se o extrato existente sabidamente não tem lançamentos (nada se perde ao excluir).
func (e *extratoExistente) vazio() bool { return e.lancamentos != nil && *e.lancamentos == 0 }

// competenciaImportavel recusa importar sobre um extrato IMPORTADO (o painel não mostra
// "Importar" nesse caso) ou PROCESSANDO. Um extrato IMPORTADO pode estar vazio: o
// processamento de um extrato de outro mês pode criar o do mês seguinte sem lançamentos
// (#855). Com substituir, um extrato IMPORTADO que o painel deixa excluir é devolvido para ser
// excluído antes do envio, o mesmo caminho do painel (excluir e importar). No envio manual
// (CSV, XLS…), substituir é recusado: o arquivo só é importado em até 45 dias, e a exclusão
// deixaria o mês sem extrato até lá (#920). Sem substituir, a recusa não sugere --substituir:
// um arquivo manual por cima do importado poderia duplicar os lançamentos (#921).
//
// A exceção é PROCESSANDO com o botão "Importar" do painel quando a competência está
// comprovadamente vazia (aguardando = true): é como ela fica depois de excluir o extrato. O
// mesmo par aparece logo depois de uma importação, e importar de novo duplicaria os
// lançamentos (#1035): por isso só segue com extrato/info confirmando zero lançamentos e sem
// uma importação recente da conta em acoes.jsonl (lista de permissão, não de bloqueio).
func competenciaImportavel(ctx context.Context, s streams, g api.Getter, alvo extratoAlvo, substituir, manual bool) (existente *extratoExistente, aguardando bool, err error) {
	e, err := extratoDoAlvo(ctx, g, alvo)
	if err != nil {
		return nil, false, err
	}
	mes := alvo.mes.Format("01/2006")
	switch situacaoDe(e) {
	case "PROCESSANDO":
		if !e.AguardaArquivo() {
			return nil, false, fmt.Errorf("o extrato de %s ainda está em processamento; aguarde e confira com `ctbz extratos`", mes)
		}
		if err := aguardaArquivoVazio(ctx, g, alvo); err != nil {
			return nil, false, err
		}
		fmt.Fprintf(s.err, "A competência %s aparece como PROCESSANDO com o botão \"Importar\" do painel e sem lançamentos, como fica depois "+
			"de excluir o extrato: segue a importação.\n", mes)
		if substituir {
			fmt.Fprintf(s.err, "Nada a substituir: a competência %s está sem lançamentos, à espera de um arquivo; segue a importação sem excluir.\n", mes)
		}
		return nil, true, nil
	case "IMPORTADO":
		if manual && substituir {
			return nil, false, usageError{fmt.Errorf("--substituir só vale para OFX e PDF: este formato vai pela Central de Documentos e a "+
				"Contabilizei o importa manualmente, em até 45 dias, e excluir o extrato atual deixaria %s sem extrato até lá; se é "+
				"isso mesmo, exclua antes com `ctbz extratos excluir` e envie o arquivo sem --substituir", mes)}
		}
		if manual {
			return nil, false, fmt.Errorf("o extrato de %s já foi importado (veja %s); um arquivo que não é OFX nem PDF iria para a "+
				"importação manual e poderia duplicar os lançamentos. Se ele complementa o extrato importado, envie-o pela "+
				"Central de Documentos do painel", mes, comandoConferirExtrato(alvo))
		}
		info, err := api.BuscarExtratoInfo(ctx, g, alvo.conta, alvo.ano(), alvo.mesNum())
		if substituir {
			if err != nil {
				return nil, false, err
			}
			if !info.PermiteExclusaoExtrato {
				return nil, false, fmt.Errorf("o extrato de %s não pode ser substituído: os contadores já concluíram a classificação dele (o painel também não deixa excluir)", mes)
			}
			return &extratoExistente{lancamentos: info.QuantidadeLancamentos}, false, nil
		}
		if err == nil && info.QuantidadeLancamentos != nil && *info.QuantidadeLancamentos == 0 {
			return nil, false, fmt.Errorf("o extrato de %s já aparece como IMPORTADO, mas sem nenhum lançamento (o processamento do extrato de outro mês "+
				"pode tê-lo criado vazio); para trocá-lo por este arquivo, rode o mesmo comando com --substituir", mes)
		}
		return nil, false, fmt.Errorf("o extrato de %s já foi importado (veja %s); para trocá-lo por este arquivo, rode o mesmo comando com --substituir "+
			"(risco alto: exclui o extrato atual e as classificações dele)", mes, comandoConferirExtrato(alvo))
	}
	if substituir {
		fmt.Fprintf(s.err, "Nada a substituir: o extrato de %s não foi importado; segue a importação normal.\n", mes)
	}
	return nil, false, nil
}

// janelaProcessamento é por quanto tempo depois de concluir uma importação pela CLI uma
// competência PROCESSANDO com o botão "Importar" ainda é tratada como extrato recém-importado.
const janelaProcessamento = 30 * time.Minute

// aguardaArquivoVazio confirma que a competência PROCESSANDO com o botão "Importar" está à
// espera de um arquivo, e não processando um extrato recém-importado: extrato/info precisa
// dizer zero lançamentos e acoes.jsonl não pode ter uma importação recente da conta. Sem essa
// prova, recusa.
func aguardaArquivoVazio(ctx context.Context, g api.Getter, alvo extratoAlvo) error {
	mes := alvo.mes.Format("01/2006")
	conferir := fmt.Sprintf("confira com `ctbz extratos` e %s em alguns minutos em vez de importar de novo", comandoConferirExtrato(alvo))
	if quando, ok := importacaoRecente(alvo.conta); ok {
		return fmt.Errorf("o extrato de %s aparece como PROCESSANDO com o botão \"Importar\" do painel, e a CLI enviou a conclusão de uma importação desta "+
			"conta às %s, há menos de %d minutos: o extrato pode estar sendo processado; %s", mes, quando.Local().Format("15:04"),
			int(janelaProcessamento.Minutes()), conferir)
	}
	info, err := api.BuscarExtratoInfo(ctx, g, alvo.conta, alvo.ano(), alvo.mesNum())
	switch {
	case err != nil:
		return fmt.Errorf("o extrato de %s aparece como PROCESSANDO com o botão \"Importar\" do painel, estado que também aparece logo depois "+
			"de uma importação, e não foi possível contar os lançamentos (%v); %s", mes, err, conferir)
	case info.QuantidadeLancamentos == nil:
		return fmt.Errorf("o extrato de %s aparece como PROCESSANDO com o botão \"Importar\" do painel, estado que também aparece logo depois "+
			"de uma importação, e a Contabilizei não informou quantos lançamentos ele tem; %s", mes, conferir)
	case *info.QuantidadeLancamentos != 0:
		return fmt.Errorf("o extrato de %s ainda está em processamento (PROCESSANDO com o botão \"Importar\" do painel e %d lançamentos), como "+
			"fica logo depois de uma importação; %s. Para trocá-lo por outro arquivo, espere ele ficar IMPORTADO e use --substituir",
			mes, *info.QuantidadeLancamentos, conferir)
	}
	return nil
}

// importacaoRecente procura em acoes.jsonl uma conclusão de importação (eventoUploadExtrato)
// da conta, na empresa da sessão, enviada ou sem resposta há menos de janelaProcessamento. O
// registro não guarda a competência: vale qualquer mês da conta. Sem registro, devolve false.
func importacaoRecente(conta int64) (time.Time, bool) {
	store, err := ctbz.DefaultStore()
	if err != nil {
		return time.Time{}, false
	}
	cnpj := ""
	if sess, err := store.LoadSession(); err == nil {
		cnpj = currentCNPJ(sess)
		if cnpj == "" {
			cnpj = sess.CNPJ
		}
	}
	acoes, _, err := store.LoadAcoes()
	if err != nil {
		return time.Time{}, false
	}
	limite := now().Add(-janelaProcessamento)
	id := fmt.Sprint(conta)
	for i := len(acoes) - 1; i >= 0; i-- {
		a := acoes[i]
		if a.ID == id && strings.HasSuffix(a.Caminho, api.PathEventoUploadExtrato) && a.Resultado != ctbz.ResultadoRecusada &&
			a.Data.After(limite) && (cnpj == "" || a.CNPJ == "" || a.CNPJ == cnpj) {
			return a.Data, true
		}
	}
	return time.Time{}, false
}

// conferirImportado relê o extrato depois da importação e devolve quantos lançamentos ele tem
// (nil se não deu para saber). Em processamento, orienta a conferir depois e a não importar de
// novo: o botão "Importar" do painel pode continuar visível nesse estado (#1035). Importado sem
// lançamentos, avisa: a competência pareceria resolvida sem nada dentro.
func conferirImportado(ctx context.Context, s streams, g api.Getter, alvo extratoAlvo, sit string) any {
	if sit == "PROCESSANDO" {
		fmt.Fprintf(s.err, "A Contabilizei está processando o extrato; em alguns minutos confira com `ctbz extratos` e %s. Não rode "+
			"`ctbz extratos importar` de novo para este mês, mesmo que o painel ainda mostre o botão \"Importar\": a importação foi concluída.\n",
			comandoConferirExtrato(alvo))
	}
	if sit != "IMPORTADO" {
		return nil
	}
	info, err := api.BuscarExtratoInfo(ctx, g, alvo.conta, alvo.ano(), alvo.mesNum())
	if err != nil {
		fmt.Fprintln(s.err, "aviso: extrato importado, mas não foi possível contar os lançamentos:", err)
		return nil
	}
	if info.QuantidadeLancamentos == nil {
		return nil
	}
	if *info.QuantidadeLancamentos == 0 {
		fmt.Fprintf(s.err, "aviso: o extrato de %s ficou IMPORTADO sem nenhum lançamento; confira o arquivo e, se ele tem movimentações, "+
			"abra um chamado no painel\n", alvo.mes.Format("01/2006"))
	}
	return *info.QuantidadeLancamentos
}

// comandoConferirExtrato é o comando que mostra o que entrou no extrato da competência.
func comandoConferirExtrato(alvo extratoAlvo) string {
	return fmt.Sprintf("`ctbz extratos lancamentos --conta-bancaria %d --competencia %s`", alvo.conta, alvo.mes.Format("2006-01"))
}

// envioIncerto diz se a falha de um envio deixa o resultado incerto e devolve como descrevê-la
// e a causa: sem resposta (*erroSemResposta) ou erro 5xx de servidor ou gateway (502, 504…),
// que pode chegar depois de o backend aplicar a escrita. 560 (regra de negócio) e os erros de
// negócio conhecidos são recusas definitivas.
func envioIncerto(err error) (falha string, causa error, ok bool) {
	var semResposta *erroSemResposta
	if errors.As(err, &semResposta) {
		return "a conexão falhou", semResposta.causa, true
	}
	var we *ctbz.WriteError
	if errors.As(err, &we) && we.Status >= 500 && we.Status != 560 && traduzErroImportacao(err) == err {
		return fmt.Sprintf("o servidor respondeu com erro (HTTP %d)", we.Status), err, true
	}
	return "", nil, false
}

// falhaDepoisDeExcluir explica uma falha definitiva da importação depois que --substituir
// excluiu o extrato antigo. Relê a competência em vez de supor que ela voltou a ficar
// pendente: depois de um envio recusado ela já foi vista PROCESSANDO por minutos (#901), e aí
// importar por cima não é permitido. Com o botão "Importar" do painel, PROCESSANDO é a espera
// por um novo arquivo, e importar de novo é o caminho.
func falhaDepoisDeExcluir(ctx context.Context, g api.Getter, alvo extratoAlvo, err error) error {
	mes := alvo.mes.Format("01/2006")
	e, rerr := extratoDoAlvo(ctx, g, alvo)
	sit := situacaoDe(e)
	switch {
	case rerr != nil:
		return fmt.Errorf("o extrato antigo de %s foi excluído e o novo arquivo não foi importado; não foi possível reler a competência (%v): "+
			"confira com `ctbz extratos` antes de importar de novo: %w", mes, rerr, err)
	case e.AguardaArquivo():
		return fmt.Errorf("o extrato antigo de %s foi excluído e a competência está PROCESSANDO à espera de um arquivo (o painel mostra \"Importar\"), "+
			"mas o novo arquivo não foi importado (rode ctbz extratos importar de novo, sem precisar de --substituir): %w", mes, err)
	case sit == "PROCESSANDO":
		return fmt.Errorf("o extrato antigo de %s foi excluído e a competência está PROCESSANDO; espere ela sair desse estado e confira com "+
			"`ctbz extratos` antes de importar de novo (sem --substituir): %w", mes, err)
	case sit == "IMPORTADO":
		return fmt.Errorf("o extrato antigo de %s foi excluído, mas a competência aparece como IMPORTADO; confira com %s antes de importar de novo: %w",
			mes, comandoConferirExtrato(alvo), err)
	}
	situacao := "não aparece entre os extratos"
	if sit != "" {
		situacao = "está " + semControle(sit)
	}
	return fmt.Errorf("o extrato antigo de %s foi excluído e a competência %s, mas o novo arquivo não foi importado "+
		"(rode ctbz extratos importar de novo, sem precisar de --substituir): %w", mes, situacao, err)
}

// enviarPelaCentral envia o extrato pela Central de Documentos (envio único). Uma falha de
// resultado incerto é *importacaoIncerta: o arquivo pode ter chegado.
func enviarPelaCentral(ctx context.Context, snd api.Sender, e api.ExtratoDocumentos) error {
	err := api.EnviarExtratoDocumentos(ctx, snd, e)
	if err == nil {
		return nil
	}
	if falha, causa, ok := envioIncerto(err); ok {
		return &importacaoIncerta{fmt.Errorf("%s no envio do arquivo, que pode ou não ter chegado à Contabilizei; "+
			"confira na Central de Documentos do painel antes de enviar de novo (`ctbz extratos` continua PENDENTE "+
			"mesmo depois de um envio manual): %w", falha, causa)}
	}
	return fmt.Errorf("a Contabilizei recusou o arquivo: %w", err)
}

// importacaoIncerta é a falha da importação cujo resultado só se sabe conferindo: quem a recebe
// não pode afirmar que nada foi importado nem mandar repetir.
type importacaoIncerta struct{ err error }

func (e *importacaoIncerta) Error() string { return e.err.Error() }

func (e *importacaoIncerta) Unwrap() error { return e.err }

// situacoesSemImportacao são as situações em que a competência sabidamente não tem extrato
// importado nem em processamento.
var situacoesSemImportacao = map[string]bool{"": true, "PENDENTE": true, "ABERTO": true}

// orientarEnvioIncerto explica uma falha de resultado incerto no envio do arquivo (passo 1).
// Sem a conclusão (passo 3), nada entra na contabilidade: só se a competência continua sem
// importação (lista de permissão, #874), repetir é seguro e só substitui o arquivo, que vai com
// o mesmo nome. Qualquer outra situação, inclusive PROCESSANDO com o botão "Importar" do painel
// (que também é o estado logo depois de uma importação, #1036), manda conferir antes de repetir.
func orientarEnvioIncerto(ctx context.Context, g api.Getter, alvo extratoAlvo, falha string, causa error) error {
	mes := alvo.mes.Format("01/2006")
	e, rerr := extratoDoAlvo(ctx, g, alvo)
	sit := situacaoDe(e)
	switch {
	case rerr != nil:
		return &importacaoIncerta{fmt.Errorf("%s no envio do arquivo e a escrita pode ou não ter sido aplicada; confira antes de repetir: %w (e não foi possível reler a situação do extrato: %v)",
			falha, causa, rerr)}
	case e.AguardaArquivo():
		return &importacaoIncerta{fmt.Errorf("%s no envio do arquivo e o extrato de %s aparece como PROCESSANDO com o botão \"Importar\" do painel, "+
			"como fica depois de excluir o extrato e também logo depois de uma importação; confira com `ctbz extratos` e %s antes de repetir: %w",
			falha, mes, comandoConferirExtrato(alvo), causa)}
	case !situacoesSemImportacao[sit]:
		return &importacaoIncerta{fmt.Errorf("%s no envio do arquivo e o extrato de %s aparece como %s; confira com %s antes de repetir: %w",
			falha, mes, semControle(sit), comandoConferirExtrato(alvo), causa)}
	}
	situacao := "não aparece entre os extratos"
	if sit != "" {
		situacao = "continua " + sit
	}
	return fmt.Errorf("%s no envio do arquivo, mas o extrato de %s %s: nada foi importado e é seguro rodar o mesmo comando de novo (%v)",
		// O estado foi relido e provou que nada entrou: o aviso genérico de "pode ter sido
		// aplicada" não vale mais.
		falha, mes, situacao, strings.TrimSuffix(causa.Error(), "; "+ctbz.AvisoPossivelmenteAplicada))
}

// validarContaUpload confere se a conta aceita upload no formato do arquivo. OFX fora da lista
// passa com um aviso: o painel o importa pela tela "Importar extrato" mesmo quando o banco não
// o lista (o Inter lista PDF, XLS e CSV), e a Contabilizei valida o arquivo no envio (#1011).
func validarContaUpload(ini *api.UploadExtratoInit, idConta int64, formato string) (aviso string, err error) {
	for _, b := range ini.Bancos {
		for _, c := range b.ContasBancarias {
			if c.ID != idConta {
				continue
			}
			if !c.StatusInformado {
				return "", errors.New("a Contabilizei não informou se a conta é integrada (campo statusIntegracao ausente na resposta); " +
					"nada foi enviado: tente de novo e, se continuar, abra uma issue")
			}
			if c.StatusIntegracao == "INTEGRADA" {
				return "", errors.New("a conta é integrada: a importação é feita automaticamente, não precisa enviar extrato")
			}
			if b.FormatosDisponiveisUpload == nil {
				return "", errors.New("a Contabilizei não informou os formatos que o banco da conta aceita (campo formatosDisponiveisUpload ausente na resposta); " +
					"nada foi enviado: tente de novo e, se continuar, abra uma issue")
			}
			if len(b.FormatosDisponiveisUpload) == 0 && formato != "OFX" {
				return "", usageError{fmt.Errorf("o banco desta conta não lista nenhum formato de extrato; este arquivo é .%s", strings.ToLower(formato))}
			}
			for _, fmtOK := range b.FormatosDisponiveisUpload {
				if strings.EqualFold(fmtOK, formato) {
					return "", nil
				}
			}
			if formato == "OFX" {
				aceitos := ""
				if len(b.FormatosDisponiveisUpload) > 0 {
					aceitos = " (" + juntarComOu(b.FormatosDisponiveisUpload) + ")"
				}
				return "aviso: o banco desta conta não lista OFX entre os formatos aceitos" + aceitos + ", mas o painel importa OFX " +
					"pela tela \"Importar extrato\"; se a Contabilizei recusar o arquivo, a mensagem diz o motivo", nil
			}
			return "", usageError{fmt.Errorf("o banco desta conta aceita extratos em %s; este arquivo é .%s",
				juntarComOu(b.FormatosDisponiveisUpload), strings.ToLower(formato))}
		}
	}
	return "", fmt.Errorf("a conta %d não aparece entre as contas para importação; veja ctbz contas-bancarias", idConta)
}

// juntarComOu junta uma lista em português: "PDF", "PDF ou XLS", "PDF, XLS ou CSV".
func juntarComOu(itens []string) string {
	if len(itens) < 2 {
		return strings.Join(itens, "")
	}
	return strings.Join(itens[:len(itens)-1], ", ") + " ou " + itens[len(itens)-1]
}

// periodoLiberado recusa a importação quando há um período anterior com importação pendente.
func periodoLiberado(p *api.PermiteImportacao, alvo extratoAlvo) error {
	for _, per := range p.PeriodosDeImportacao {
		anterior := per.Ano < alvo.ano() || (per.Ano == alvo.ano() && per.Mes < alvo.mesNum())
		if anterior && per.TemLancamentoPendente == nil {
			return fmt.Errorf("a Contabilizei não informou se há importação pendente em %02d/%d (campo temLancamentoPendente ausente na resposta); "+
				"nada foi enviado: tente de novo e, se continuar, abra uma issue", per.Mes, per.Ano)
		}
		if anterior && *per.TemLancamentoPendente {
			msg := per.Mensagem
			if msg == "" {
				msg = "importe os períodos anteriores primeiro"
			}
			return fmt.Errorf("há importação pendente em %02d/%d: %s", per.Mes, per.Ano, msg)
		}
	}
	return nil
}

// saldoEnviado é o saldo do último dia que vai na conclusão do OFX e o que a Contabilizei leu.
type saldoEnviado struct {
	valor      float64
	lido       *float64 // nil se a Contabilizei não leu saldo (ou no --dry-run)
	divergente bool     // o valor é o de --saldo-final, no lugar de um lido diferente ou ausente
}

// saldoConfirmado lê o saldo do último dia que a Contabilizei extraiu do OFX e decide o que vai
// na conclusão (ADR-0024). Sem --saldo-final, vai o lido: no terminal pergunta, com --yes aceita.
// Com --saldo-final igual ao lido, vai ele. Se a Contabilizei não leu saldo ou leu R$ 0,00 (visto
// com um OFX do Banco Inter que tinha saldo), vai o da flag, com aviso, como quem corrige o
// campo na tela do painel. Lido diferente e não zero é indício de flag errada (digitação, outra
// conta ou outro mês): no terminal, sem --yes, mostra os dois e pergunta; senão, a importação
// para (#1043). No --dry-run não há arquivo enviado: usa --saldo-final ou zero.
func saldoConfirmado(ctx context.Context, snd api.Sender, s streams, g api.Getter, alvo extratoAlvo, nome string, esperado *int64, yes bool) (saldoEnviado, error) {
	if _, simulado := snd.(dryRunSender); simulado {
		if esperado != nil {
			fmt.Fprintln(s.err, "Simulação: o saldo lido pela Contabilizei só é conhecido depois do envio; o corpo abaixo usa --saldo-final. "+
				"Se o lido for diferente e não zero, a importação para antes da conclusão.")
			return saldoEnviado{valor: reais(*esperado)}, nil
		}
		fmt.Fprintln(s.err, "Simulação: o saldo do último dia só é conhecido depois do envio; o corpo abaixo usa 0.")
		return saldoEnviado{}, nil
	}
	info, err := api.BuscarInfoExtrato(ctx, g, alvo.conta, alvo.ano(), alvo.mesNum(), nome)
	if err != nil {
		return saldoEnviado{}, fmt.Errorf("o arquivo foi enviado, mas não foi possível ler o saldo (importação não concluída): %w", err)
	}
	if info.ForaDoPeriodo() {
		return saldoEnviado{}, fmt.Errorf("o extrato não é de %s (importação não concluída)", alvo.mes.Format("01/2006"))
	}
	lido := info.Saldo()
	if esperado != nil {
		flag := saldoEnviado{valor: reais(*esperado), lido: lido, divergente: true}
		switch {
		case lido == nil:
			fmt.Fprintf(s.err, "aviso: a Contabilizei não leu o saldo do último dia do arquivo; vai o de --saldo-final, %s\n", formatarCentavos(*esperado))
			return flag, nil
		case *esperado == centavos(*lido):
			fmt.Fprintf(s.err, "Saldo do último dia: %s (lido pela Contabilizei e igual a --saldo-final)\n", formatarCentavos(*esperado))
			return saldoEnviado{valor: *lido, lido: lido}, nil
		case centavos(*lido) == 0:
			fmt.Fprintf(s.err, "aviso: a Contabilizei leu o saldo do último dia como R$ 0,00; vai o de --saldo-final, %s\n", formatarCentavos(*esperado))
			return flag, nil
		}
		msg := fmt.Sprintf("Saldo do último dia lido pela Contabilizei: %s, diferente de --saldo-final %s",
			formatarCentavos(centavos(*lido)), formatarCentavos(*esperado))
		if yes || !s.interactive {
			return saldoEnviado{}, fmt.Errorf("%s (importação não concluída); confira o saldo final do arquivo: se o certo é o de --saldo-final, "+
				"rode o comando num terminal, sem --yes, para confirmar a troca; se é o lido, rode sem --saldo-final", msg)
		}
		if !perguntar(s, msg+". Enviar o de --saldo-final, "+formatarCentavos(*esperado)+"?") {
			return saldoEnviado{}, errors.New("saldo não confirmado (o arquivo foi enviado, mas a importação não foi concluída)")
		}
		return flag, nil
	}
	if lido == nil {
		return saldoEnviado{}, errors.New("a Contabilizei não leu o saldo do último dia do arquivo; informe-o com --saldo-final (importação não concluída)")
	}
	msg := fmt.Sprintf("Saldo do último dia lido pela Contabilizei: %s", formatarCentavos(centavos(*lido)))
	switch {
	case yes || !s.interactive:
		fmt.Fprintln(s.err, msg)
	case !perguntar(s, msg+". Confere com o extrato?"):
		return saldoEnviado{}, errors.New("saldo não confirmado (o arquivo foi enviado, mas a importação não foi concluída)")
	}
	return saldoEnviado{valor: *lido, lido: lido}, nil
}

// saldoLocalOFX lê o saldo final do próprio OFX (LEDGERBAL/BALAMT), em centavos. Só serve para
// recusar cedo um --saldo-final que contradiz o arquivo: false se o arquivo não traz um saldo
// legível, e aí nada é concluído por ele.
func saldoLocalOFX(ofx []byte) (int64, bool) {
	s := string(ofx)
	i := strings.Index(strings.ToUpper(s), "<LEDGERBAL>")
	if i < 0 {
		return 0, false
	}
	resto := s[i:]
	j := strings.Index(strings.ToUpper(resto), "<BALAMT>")
	if j < 0 {
		return 0, false
	}
	resto = resto[j+len("<BALAMT>"):]
	if k := strings.IndexAny(resto, "<\r\n"); k >= 0 {
		resto = resto[:k]
	}
	c, err := parseValor(resto)
	if err != nil {
		return 0, false
	}
	return c, true
}

// saldoValor é o saldo enviado na conclusão (nil se nenhum foi enviado: PDF ou envio manual).
func saldoValor(s *saldoEnviado) *float64 {
	if s == nil {
		return nil
	}
	return &s.valor
}

// saldoLido é o saldo que a Contabilizei leu do OFX (nil se não leu ou não houve leitura).
func saldoLido(s *saldoEnviado) *float64 {
	if s == nil {
		return nil
	}
	return s.lido
}

// tamanhoArquivo mostra o tamanho em bytes, KB ou MB.
func tamanhoArquivo(n int) string {
	switch {
	case n < 1<<10:
		return fmt.Sprintf("%d bytes", n)
	case n < 1<<20:
		return fmt.Sprintf("%d KB", (n+1<<10-1)>>10)
	}
	return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
}

// semExtratoInfo560 reconhece o 560 de extrato/info quando a competência não tem arquivo
// importado para baixar (#1049). Outras respostas 560 não são "sem extrato".
func semExtratoInfo560(err error) bool {
	var he *ctbz.HTTPError
	return errors.As(err, &he) && he.Status == 560 &&
		strings.Contains(string(he.Body), "Erro ao gerar a url assinada para download do extrato")
}

func newExtratosExcluirCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "excluir",
		Short: "Exclui o extrato importado de uma conta num mês",
		Long: `Exclui o extrato importado de uma conta na competência, por exemplo depois de enviar o
arquivo errado (risco alto). A importação volta a ficar pendente e as classificações e
informações adicionais das movimentações se perdem; não dá para desfazer, só reimportar e
reclassificar. Se os contadores já concluíram a classificação, o painel não deixa excluir, e a
CLI também não.

Antes de enviar, a CLI lê a situação da competência; se a leitura falhar, termina com erro
sem enviar nada (sem ela não dá para confirmar a exclusão depois).

Depois da exclusão, a competência fica PROCESSANDO com o botão "Importar" do painel e sem
lançamentos até um novo arquivo entrar: importe-o com ctbz extratos importar. Nesse estado
não há o que excluir, e o comando termina com erro sem enviar nada. O mesmo par (PROCESSANDO
com o botão) aparece nos minutos em que a Contabilizei processa um extrato recém-importado: se
extrato/info mostra lançamentos (ou não diz quantos), o comando também termina sem enviar
nada, mas manda esperar o processamento terminar e rodar de novo.

Com a competência em processamento sem o botão "Importar" (já visto depois de um arquivo
recusado), a Contabilizei pode aceitar a exclusão sem mudar nada. A confirmação avisa disso e,
se a competência estava e continua PROCESSANDO, o comando termina com erro em vez de informar a
exclusão: importe o arquivo pela tela "Importar extrato" do painel ou abra um chamado. Se ela
só passou a PROCESSANDO depois do envio, sem o botão, a exclusão vale: espere a competência sair
desse estado e confira com ctbz extratos antes de importar de novo.

Pede "confirmo" no terminal (--yes em scripts) e aceita --dry-run.`,
		Example: `  ctbz extratos excluir --conta-bancaria 1000000000000001 --competencia 2026-09`,
		Args:    exactArgs(0, "nenhum argumento"),
		RunE: func(cmd *cobra.Command, _ []string) error {
			alvo, err := extratoFlags(cmd)
			if err != nil {
				return err
			}
			f, err := outputFormat(cmd, "")
			if err != nil {
				return err
			}
			s := streamsOf(cmd)
			ctx := cmd.Context()
			g := sessionGetter{s}
			info, err := api.BuscarExtratoInfo(ctx, g, alvo.conta, alvo.ano(), alvo.mesNum())
			if err != nil {
				if semExtratoInfo560(err) {
					return usageError{fmt.Errorf("não há extrato importado em %s para excluir: a competência está ABERTA e a Contabilizei não tem arquivo para baixar", alvo.mes.Format("01/2006"))}
				}
				return err
			}
			if !info.PermiteExclusaoExtrato {
				return errors.New("este extrato não pode ser excluído: os contadores já concluíram a classificação dele")
			}
			mes := alvo.mes.Format("01/2006")
			op := operacao{Risco: riscoAlto, ID: fmt.Sprint(alvo.conta), Resumo: fmt.Sprintf("Excluir o extrato de %s da conta %d", mes, alvo.conta),
				Consequencia: "A importação volta a ficar pendente e você terá de importar um novo arquivo. As classificações e informações adicionais das movimentações se perdem. Não dá para desfazer."}
			// Em PROCESSANDO, o DELETE já respondeu 200 sem mudar nada (#1012): avisa antes e confere
			// depois. Sem a leitura de antes, a de depois não confirma nada (#1038): não envia.
			extAntes, err := extratoDoAlvo(ctx, g, alvo)
			if err != nil {
				return fmt.Errorf("lendo a situação do extrato de %s antes de excluir (nada foi enviado): %w", mes, err)
			}
			antes := situacaoDe(extAntes)
			if extAntes.AguardaArquivo() {
				// Sem lançamentos, é como a competência fica depois de excluir: não há o que excluir.
				// Com lançamentos (ou sem a contagem), é um extrato recém-importado em processamento (#1037).
				if info.QuantidadeLancamentos != nil && *info.QuantidadeLancamentos == 0 {
					return fmt.Errorf("não há extrato importado em %s para excluir: a competência está PROCESSANDO à espera de um arquivo "+
						"(o painel mostra \"Importar\") e sem nenhum lançamento; importe-o com ctbz extratos importar", mes)
				}
				lancs := "a Contabilizei não informou quantos lançamentos ele tem"
				if info.QuantidadeLancamentos != nil {
					lancs = fmt.Sprintf("ele tem %d lançamentos", *info.QuantidadeLancamentos)
				}
				return fmt.Errorf("o extrato de %s está em processamento (PROCESSANDO com o botão \"Importar\" do painel, como fica logo depois "+
					"de uma importação) e %s: nada foi enviado. Espere alguns minutos, confira com `ctbz extratos` e rode o comando de novo "+
					"quando ele aparecer como IMPORTADO", mes, lancs)
			}
			if antes == "PROCESSANDO" {
				op.Consequencia += fmt.Sprintf(" O extrato de %s está em processamento: a exclusão pode não ter efeito (já visto depois de um arquivo recusado).", mes)
			}
			enviado, err := escrever(cmd, op, func(snd api.Sender) error { return api.ExcluirExtrato(ctx, snd, alvo.conta, alvo.ano(), alvo.mesNum()) })
			if err != nil || !enviado {
				return err
			}
			var situacaoExtrato any
			lembrete := fmt.Sprintf("Não se esqueça de importar o extrato de %s de novo (ctbz extratos importar).", mes)
			depois, err := extratoDoAlvo(ctx, g, alvo)
			sit := situacaoDe(depois)
			switch {
			case err != nil:
				fmt.Fprintln(s.err, "aviso: extrato excluído, mas não foi possível reler os extratos:", err)
			case depois.AguardaArquivo():
				// Depois de excluir, a competência fica PROCESSANDO com o botão "Importar" até o novo
				// arquivo. Antes ela não estava assim (seria recusada acima), então a exclusão mudou algo.
				situacaoExtrato = sit
				lembrete = fmt.Sprintf("Não se esqueça de importar o extrato de %s de novo (ctbz extratos importar); até lá a competência "+
					"aparece como PROCESSANDO, com o botão \"Importar\" no painel.", mes)
			case sit == "PROCESSANDO" && antes == "PROCESSANDO":
				// Só aqui o PROCESSANDO depois do envio indica que a exclusão pode não ter tido efeito.
				return fmt.Errorf("a Contabilizei aceitou a exclusão, mas o extrato de %s estava e continua PROCESSANDO: não foi possível confirmar a exclusão. "+
					"Enquanto ele estiver em processamento, a CLI não importa outro arquivo: importe o OFX ou o PDF pela tela "+
					"\"Importar extrato\" do painel ou abra um chamado", mes)
			case sit == "PROCESSANDO":
				// PROCESSANDO sem o botão "Importar" depois de excluir um extrato que não estava
				// PROCESSANDO: a exclusão valeu, mas a competência ainda não aguarda arquivo (#901).
				situacaoExtrato = sit
				lembrete = fmt.Sprintf("aviso: extrato excluído, e a competência de %s está PROCESSANDO; espere ela sair desse estado e confira com "+
					"`ctbz extratos` antes de importar de novo (ctbz extratos importar).", mes)
			default:
				situacaoExtrato = nilIfEmpty(sit)
			}
			fmt.Fprintln(s.err, lembrete)
			rec := resultadoEscrita("excluir-extrato", "excluido", alvo.conta).
				Add("competencia", "Competência", mes).
				Add("situacao_extrato", "Situação do extrato", situacaoExtrato)
			return output.Write(s.out, f, rec)
		},
	}
	addContaBancariaFlag(cmd)
	addCompetenciaFlag(cmd)
	addWriteFlags(cmd)
	return cmd
}
