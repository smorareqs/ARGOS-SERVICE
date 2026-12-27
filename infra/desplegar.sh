#!/bin/bash
# Despliega ARGOS en AWS (stack ARGOS, us-east-2): infraestructura, backend y web.
#   infra/desplegar.sh            todo
#   infra/desplegar.sh infra      solo los recursos de AWS
#   infra/desplegar.sh backend    solo API y worker
#   infra/desplegar.sh web        solo la web
# Requiere AWS CLI con sesion iniciada, Go 1.27 o Docker (backend) y Node 22 (web). El repo
# WEB va al lado de este. La primera vez hay que indicar que IP entra a la base:
#   DB_IP=1.2.3.4 infra/desplegar.sh
set -euo pipefail
export MSYS_NO_PATHCONV=1 AWS_REGION=us-east-2 AWS_PAGER=
WHAT=${1:-todo}
cd "$(dirname "$0")/.."
ROOT=$(pwd -W 2>/dev/null || pwd)

output() { aws cloudformation describe-stacks --stack-name ARGOS --query "Stacks[0].Outputs[?OutputKey=='$1'].OutputValue" --output text | tr -d '\r'; }
stack() {
  aws cloudformation deploy --stack-name ARGOS --template-file infra/argos.yaml --capabilities CAPABILITY_NAMED_IAM \
    --tags Proyecto=ARGOS --no-fail-on-empty-changeset ${1:+--parameter-overrides "$@"}
}

if [[ $WHAT =~ ^(todo|infra)$ ]]; then
  aws cloudformation deploy --region us-east-1 --stack-name ARGOS-certificado --template-file infra/certificado.yaml \
    --tags Proyecto=ARGOS --no-fail-on-empty-changeset --parameter-overrides ApiDomain=argos.themis.com.gt HostedZoneId=Z08583613POMEDBRQQL6O
  CERT=$(aws cloudformation describe-stacks --region us-east-1 --stack-name ARGOS-certificado --query 'Stacks[0].Outputs[0].OutputValue' --output text | tr -d '\r')
  stack "CertificateArn=$CERT" ${DB_IP:+DbAccessCidr=$DB_IP/32}
  # CloudFront crea su grupo de seguridad con el primer despliegue: solo desde el
  # se alcanza la API.
  SG=$(aws ec2 describe-security-groups --filters "Name=vpc-id,Values=$(output VpcId)" "Name=group-name,Values=CloudFront-VPCOrigins-Service-SG" \
    --query 'SecurityGroups[0].GroupId' --output text | tr -d '\r')
  stack "OriginSecurityGroupId=$SG"
fi

if [[ $WHAT =~ ^(todo|backend)$ ]]; then
  # Secretos en Parameter Store: se generan una vez y no se vuelven a tocar.
  secret() {
    aws ssm get-parameter --name "/argos/prod/$1" >/dev/null 2>&1 ||
      aws ssm put-parameter --name "/argos/prod/$1" --type SecureString --value "$2" --tags Key=Proyecto,Value=ARGOS >/dev/null
  }
  secret db-app-password "$(openssl rand -hex 24)"
  secret db-persona-usuario "${DB_USER:-smorareq}"
  secret db-persona-password "$(openssl rand -hex 16)"
  secret secret-key "$(openssl rand -hex 32)"
  secret field-encryption-key "$(openssl rand -base64 32)"
  secret correo-remitente "no-reply@themis.com.gt"

  VERSION=$(date -u +%Y%m%d%H%M%S)-$(git rev-parse --short HEAD)
  BUCKET=$(output OperationsBucketName)
  mkdir -p tmp/despliegue
  BUILD=(go build -buildvcs=false -trimpath -ldflags="-s -w" -o tmp/despliegue/argos ./cmd/argos)
  if go version 2>/dev/null | grep -q 'go1\.27'; then # sin Docker: gasta mucha menos memoria
    CGO_ENABLED=0 GOOS=linux GOARCH=arm64 "${BUILD[@]}"
  else
    docker run --rm -v "$ROOT:/src" -w /src -v argos_gomod:/go/pkg/mod -v argos_gobuild:/root/.cache/go-build \
      -e CGO_ENABLED=0 -e GOOS=linux -e GOARCH=arm64 golang:1.27 "${BUILD[@]}"
  fi
  aws s3 cp --only-show-errors tmp/despliegue/argos "s3://$BUCKET/despliegue/$VERSION/argos"
  aws s3 cp --only-show-errors infra/servidor.sh "s3://$BUCKET/despliegue/$VERSION/servidor.sh"
  CMD=$(aws ssm send-command --instance-ids "$(output ServerId)" --document-name AWS-RunShellScript --comment "ARGOS $VERSION" \
    --parameters "commands=[\"set -e\",\"aws s3 cp --only-show-errors s3://$BUCKET/despliegue/$VERSION/servidor.sh /root/servidor.sh\",\"bash /root/servidor.sh $VERSION $(output Url)\"]" \
    --query Command.CommandId --output text | tr -d '\r')
  STATUS=Pending
  while [[ $STATUS =~ ^(Pending|InProgress|Delayed)$ ]]; do
    sleep 4
    STATUS=$(aws ssm get-command-invocation --command-id "$CMD" --instance-id "$(output ServerId)" --query Status --output text | tr -d '\r')
  done
  aws ssm get-command-invocation --command-id "$CMD" --instance-id "$(output ServerId)" --query '[StandardOutputContent,StandardErrorContent]' --output text
  echo "Backend $VERSION: $STATUS"
  [ "$STATUS" = Success ]
fi

if [[ $WHAT =~ ^(todo|web)$ ]]; then
  cd ../WEB
  npx ng build --configuration production
  node scripts/precarga.mjs
  BUCKET=$(output WebBucketName)
  # Primero los archivos con hash (cache larga) y al final index.html, para que
  # nadie reciba una pagina que apunta a archivos que aun no estan.
  # `cp` y no `sync`: sync no toca lo que no cambio y dejaria su cache anterior.
  aws s3 cp dist/argos-web/browser "s3://$BUCKET" --recursive --only-show-errors --exclude index.html --exclude '*.js' --exclude '*.css' --cache-control "public,max-age=86400,stale-while-revalidate=2592000"
  aws s3 sync dist/argos-web/browser "s3://$BUCKET" --only-show-errors --exclude '*' --include '*.js' --include '*.css' --cache-control "public,max-age=31536000,immutable"
  aws s3 cp dist/argos-web/browser/index.html "s3://$BUCKET/index.html" --only-show-errors --cache-control "no-cache"
  aws cloudfront create-invalidation --distribution-id "$(output DistributionId)" --paths '/*' --query Invalidation.Status --output text
fi
echo "ARGOS: $(output Url)"
