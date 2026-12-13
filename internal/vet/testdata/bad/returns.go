package bad

import (
	"context"

	"github.com/nevindra/bites"
)

type Answer = bites.OneOf2[bites.OK[string], bites.NoContent]

func zeroOneOf(ctx context.Context, in struct{}) (Answer, error) {
	return Answer{}, nil // want oneof-zero "no variant is chosen"
}

func zeroVar(ctx context.Context, in struct{}) (bites.OneOf2[bites.OK[string], bites.NoContent], error) {
	var out bites.OneOf2[bites.OK[string], bites.NoContent]
	return out, nil // want oneof-zero "never given a variant"
}

func chosen(ctx context.Context, in struct{}) (Answer, error) {
	var out Answer
	out = out.B(bites.NoContent{})
	return out, nil
}

func direct(ctx context.Context, in struct{}) (Answer, error) {
	return Answer{}.A(bites.NewOK("x")), nil
}

func failed(ctx context.Context, in struct{}) (Answer, error) {
	return Answer{}, context.Canceled
}

func noCtor(ctx context.Context, in struct{}) (bites.File, error) {
	return bites.File{}, nil // want content-type "only bites.FileRoot"
}

func typed(ctx context.Context, in struct{}) (bites.File, error) {
	return bites.File{ContentType: "text/csv"}, nil // want content-type "a constructor"
}

func noType(ctx context.Context, in struct{}) (bites.Bytes, error) {
	return bites.Bytes{Body: []byte("x")}, nil // want content-type "no ContentType"
}

func emptyType(ctx context.Context, in struct{}) (bites.Bytes, error) {
	b := bites.Bytes{ContentType: "", Body: nil}
	return b, nil // want content-type "no ContentType"
}

func variant(ctx context.Context, in struct{}) (bites.OneOf2[bites.Bytes, bites.NoContent], error) {
	return bites.OneOf2[bites.Bytes, bites.NoContent]{}.A(bites.Bytes{}), nil // want content-type "no ContentType"
}

func okBytes(ctx context.Context, in struct{}) (bites.Bytes, error) {
	return bites.Bytes{ContentType: "text/plain"}, nil
}

func setLater(ctx context.Context, in struct{}) (bites.Bytes, error) {
	b := bites.Bytes{Body: []byte("x")}
	b.ContentType = "text/plain"
	return b, nil
}

func okFile(ctx context.Context, in struct{}) (bites.File, error) {
	f := bites.FileBytes("a.txt", nil, bites.Now(ctx))
	return f, nil
}

func failedFile(ctx context.Context, in struct{}) (bites.File, error) {
	return bites.File{}, context.Canceled
}
