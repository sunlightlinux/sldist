// The checks of sldist on Sunlight, run by the Jenkins Organization Folder
// of sunlightlinux on every branch and pull request of this repository
// that carries this file.
//
// It builds and tests sldist, checks every image definition, and runs
// shellcheck on the overlays' scripts. It builds no image: `sldist build`
// runs as root, and the agents run as an unprivileged user, so a branch
// or a pull request never runs code of its own as root on a build
// machine.
//
// The agent needs the `go`, `gcc` (for the race detector) and
// `shellcheck` packages. A Go older than the toolchain line of go.mod
// fetches that toolchain by itself.

// Tells ntfy how a run ended. The topic is the secret, so the whole URL
// (https://ntfy.sh/<topic>) is the Jenkins credential "ntfy-url", a secret
// text. Without the credential, or when the message cannot be sent, the
// log says so and the result of the run stays what it was.
def ntfy(String what, String priority, String tags) {
    try {
        withCredentials([string(credentialsId: 'ntfy-url', variable: 'NTFY_URL')]) {
            withEnv(["NTFY_WHAT=${what}", "NTFY_PRIORITY=${priority}", "NTFY_TAGS=${tags}"]) {
                sh '''
                    curl -fsS -m 15 -o /dev/null \
                        -H "Title: $JOB_NAME #$BUILD_NUMBER $NTFY_WHAT" \
                        -H "Priority: $NTFY_PRIORITY" -H "Tags: $NTFY_TAGS" \
                        -H "Click: $BUILD_URL" \
                        -d "$BUILD_URL" "$NTFY_URL"
                '''
            }
        }
    } catch (err) {
        echo "ntfy: not sent (${err})"
    }
}

pipeline {
    // Either build machine: nothing here touches the slpkgs trees or the
    // image builds' work directories.
    agent { label 'sunlight || sunlight2' }

    options {
        timestamps()
        timeout(time: 15, unit: 'MINUTES')
        disableConcurrentBuilds()
        buildDiscarder(logRotator(numToKeepStr: '50'))
    }

    stages {
        stage('Toolchain') {
            steps {
                sh 'go version && gcc --version | head -n 1 && shellcheck --version | sed -n 2p'
            }
        }

        stage('gofmt') {
            steps {
                // gofmt -l lists the files it would change, and exits 0
                // either way.
                sh '''
                    out=$(gofmt -l .)
                    if [ -n "$out" ]; then
                        echo "not gofmt'ed:"; echo "$out"; exit 1
                    fi
                '''
            }
        }

        stage('go vet') {
            steps {
                sh 'go vet ./...'
            }
        }

        stage('Build') {
            steps {
                // Static and for any x86-64, as it is run on build hosts.
                sh 'CGO_ENABLED=0 GOAMD64=v1 go build -trimpath -o sldist ./cmd/sldist && ./sldist version'
            }
        }

        stage('Unit tests with the race detector') {
            steps {
                sh 'go test -race -count=1 -timeout 5m ./...'
            }
        }

        stage('Image definitions') {
            steps {
                // Every images/*/image.yaml and the overlays it names.
                sh './sldist check'
            }
        }

        stage('Overlay scripts') {
            steps {
                // The programs the overlays install, and the profile.d
                // snippets login shells source.
                sh 'find overlays -type f \\( -perm -u+x -o -name "*.sh" \\) -exec shellcheck {} +'
            }
        }
    }

    // A message when a run fails, and one when the next good run follows it.
    post {
        failure {
            script { ntfy('failed', 'high', 'x') }
        }
        fixed {
            script { ntfy('is fixed', 'default', 'white_check_mark') }
        }
    }
}
