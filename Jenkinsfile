// Decision 0037: the same Makefile targets as .github/workflows/ci.yml, for a self-hosted Jenkins. The checks live in
// the Makefile; this file only installs the pinned tools and calls targets. Stages run one after another (the full
// suite and the race tests are Docker-heavy and an agent may be shared); catchError lets every stage run and turns
// the build red at the end. The agent needs Go >= 1.21 (GOTOOLCHAIN=auto fetches go.mod's toolchain, and the
// Makefile builds the tools with it), Docker, pipx, git, make and curl, and runs one build at a time (one executor):
// two full suites on one machine run it out of memory. Telegram credentials (Secret text) in Jenkins:
// telegram-bot-token, telegram-chat-id. Never run `make ci` on a server that runs the app: it exports .env to the
// tools.

def ciMake(String target) {
    withEnv(["PATH+GOBIN=${env.HOME}/go/bin", "PATH+PIPX=${env.HOME}/.local/bin", 'GOTOOLCHAIN=auto']) {
        sh "make ${target}"
    }
}

def ciStage(String target) {
    catchError(buildResult: 'FAILURE', stageResult: 'FAILURE') {
        ciMake(target)
    }
}

pipeline {
    agent any

    options {
        timeout(time: 90, unit: 'MINUTES')
        disableConcurrentBuilds(abortPrevious: true)
        buildDiscarder(logRotator(numToKeepStr: '50'))
    }

    // Weekly on master (decision 0002, amended 2026-12-29): govulncheck and trivy read live databases.
    triggers {
        cron(env.BRANCH_NAME == 'master' ? 'H 2 * * 1' : '')
    }

    stages {
        stage('tools') {
            steps { ciMake('ci_tools') }
        }
        stage('check') {
            steps { ciStage('check') }
        }
        stage('race') {
            steps { ciStage('test_race') }
        }
        stage('security') {
            steps { ciStage('ci_sec') }
        }
        stage('image') {
            steps { ciStage('ci_image') }
        }
        stage('config') {
            steps { ciStage('ci_config') }
        }
    }

    post {
        failure {
            withCredentials([
                string(credentialsId: 'telegram-bot-token', variable: 'TG_TOKEN'),
                string(credentialsId: 'telegram-chat-id', variable: 'TG_CHAT')
            ]) {
                // The bot token is part of the URL: given to curl on stdin (-K -, printf is a shell builtin), never
                // on its command line, which any user on the agent can read in ps / /proc. set +x first: Jenkins runs
                // a script without a shebang as sh -xe, and the trace would write the token, unmasked, into the
                // step's log file on the agent's disk.
                sh '''
                    set +x
                    printf 'url = "https://api.telegram.org/bot%s/sendMessage"\\n' "$TG_TOKEN" |
                    curl -fsS -m 10 -o /dev/null -K - \
                        --data-urlencode "chat_id=${TG_CHAT}" \
                        --data-urlencode "text=CI failed: ${JOB_NAME} #${BUILD_NUMBER} (${BRANCH_NAME:-?}) ${BUILD_URL}" \
                        || echo "Telegram message not sent"
                '''
            }
        }
    }
}
