#!/bin/bash
# Cambia la IP que puede entrar a PostgreSQL (la de tu casa cambia de vez en cuando).
#   infra/acceso-bd.sh            usa tu IP publica actual
#   infra/acceso-bd.sh 1.2.3.4    usa esa IP
set -euo pipefail
export MSYS_NO_PATHCONV=1 AWS_REGION=us-east-2 AWS_PAGER=
cd "$(dirname "$0")"
IP=${1:-$(curl -fsS https://checkip.amazonaws.com | tr -d '\r\n')}
aws cloudformation deploy --stack-name ARGOS --template-file argos.yaml --capabilities CAPABILITY_NAMED_IAM \
  --tags Proyecto=ARGOS --no-fail-on-empty-changeset --parameter-overrides "DbAccessCidr=$IP/32"
echo "PostgreSQL acepta conexiones desde $IP"
